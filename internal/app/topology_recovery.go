package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"

	dynamicdomain "gmha/internal/domain/dynamic"
	hadomain "gmha/internal/domain/ha"
	hbdomain "gmha/internal/domain/heartbeat"
	machinedomain "gmha/internal/domain/machine"
)

const topologyRecoveryInterval = 30 * time.Second

// StartTopologyRecovery starts the credential-free desired-state reconciler.
// It never rebuilds replication metadata or forces a primary. Async channels
// are merely restarted after their configured source is verified; MGR complete
// outage recovery is delegated to AdminAPI's GTID-aware election.
func (s *HAService) StartTopologyRecovery() {
	s.topologyRecoveryMu.Lock()
	defer s.topologyRecoveryMu.Unlock()
	if s.topologyRecoveryStop != nil || s.tasks == nil {
		return
	}
	s.topologyRecoveryStop = make(chan struct{})
	s.topologyRecoveryDone = make(chan struct{})
	s.topologyRecoveryLast = make(map[string]time.Time)
	baseCtx, cancel := context.WithCancel(context.Background())
	s.topologyRecoveryCancel = cancel
	go func(stop <-chan struct{}, done chan<- struct{}) {
		defer close(done)
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-baseCtx.Done():
				return
			case <-timer.C:
				runCtx, runCancel := context.WithTimeout(baseCtx, 20*time.Minute)
				s.reconcileTopologyRecovery(runCtx)
				runCancel()
				timer.Reset(topologyRecoveryInterval)
			}
		}
	}(s.topologyRecoveryStop, s.topologyRecoveryDone)
}

func (s *HAService) StopTopologyRecovery() {
	s.topologyRecoveryMu.Lock()
	stop, done, cancel := s.topologyRecoveryStop, s.topologyRecoveryDone, s.topologyRecoveryCancel
	s.topologyRecoveryStop, s.topologyRecoveryDone = nil, nil
	s.topologyRecoveryCancel = nil
	s.topologyRecoveryMu.Unlock()
	if stop != nil {
		cancel()
		close(stop)
		<-done
	}
}

func (s *HAService) reconcileTopologyRecovery(ctx context.Context) {
	repo, ok := s.repo.(topologyIntentRepository)
	if !ok {
		return
	}
	intents, err := repo.ListTopologyIntents(ctx)
	if err != nil {
		return
	}
	for _, intent := range intents {
		if !s.topologyRecoveryDue(intent.ClusterID) {
			continue
		}
		var recovered bool
		switch intent.Architecture {
		case hadomain.ArchitectureMGRRouter:
			err := s.reconcileMGRIntent(ctx, intent)
			recovered = err == nil
			if err != nil {
				log.Printf("MGR cluster=%q: %v", intent.ClusterID, err)
			}
		case hadomain.ArchitectureMasterSlave, hadomain.ArchitectureDualMaster, hadomain.ArchitectureMultiMaster:
			recovered = s.reconcileAsyncIntent(ctx, intent) == nil
		default:
			continue
		}
		if recovered {
			s.markTopologyRecoveryAttempt(intent.ClusterID, 2*time.Minute)
		} else {
			s.markTopologyRecoveryAttempt(intent.ClusterID, time.Minute)
		}
	}
}

func (s *HAService) topologyRecoveryDue(clusterID string) bool {
	s.topologyRecoveryMu.Lock()
	defer s.topologyRecoveryMu.Unlock()
	return time.Now().After(s.topologyRecoveryLast[clusterID])
}

func (s *HAService) markTopologyRecoveryAttempt(clusterID string, delay time.Duration) {
	s.topologyRecoveryMu.Lock()
	s.topologyRecoveryLast[clusterID] = time.Now().Add(delay)
	s.topologyRecoveryMu.Unlock()
}

func mgrMembersMatch(intent hadomain.TopologyIntent, status MGRManagementStatus) bool {
	if len(intent.Nodes) == 0 || len(intent.Nodes) != len(status.Members) || intent.MGRGroupName == "" {
		return false
	}
	expected := map[string]int{}
	for _, n := range intent.Nodes {
		port := n.Port
		if port == 0 {
			port = 3306
		}
		expected[n.MachineID] = port
	}
	seen := map[string]bool{}
	for _, m := range status.Members {
		if !m.Reachable || m.Port <= 0 || expected[m.MachineID] != m.Port || m.GroupName != intent.MGRGroupName || m.ServerUUID == "" || seen[m.ServerUUID] || m.State == "" || m.State == "UNKNOWN" {
			return false
		}
		seen[m.ServerUUID] = true
		delete(expected, m.MachineID)
	}
	return len(expected) == 0
}

func mgrCanReboot(intent hadomain.TopologyIntent, status MGRManagementStatus) bool {
	if !mgrMembersMatch(intent, status) {
		return false
	}
	for _, m := range status.Members {
		if m.State != "OFFLINE" || !m.ReadOnly || !m.SuperReadOnly || m.ApplyQueue != 0 || m.RemoteApplyQueue != 0 {
			return false
		}
	}
	return true
}

func mgrHealthPayload(intent hadomain.TopologyIntent, status MGRManagementStatus, failed bool) hbdomain.HeartbeatPayload {
	now := time.Now().UTC()
	p := hbdomain.HeartbeatPayload{MachineID: "mgr/" + intent.ClusterID, MachineName: intent.ClusterID, ClusterID: intent.ClusterID, SentAt: now}
	add := func(name string, bad bool) {
		value := 0
		if bad {
			value = 1
		}
		p.Metrics = append(p.Metrics, dynamicdomain.MetricResult{Name: "mysql_mgr_" + name, Success: true, Value: float64(value), CollectedAt: now, Labels: map[string]string{"metric_scope": "mysql", "cluster": intent.ClusterID}})
	}
	complete := mgrMembersMatch(intent, status)
	add("probe_failed", !complete)
	// An incomplete observation must not resolve a confirmed loss of service.
	if complete {
		online, writers := 0, 0
		for _, m := range status.Members {
			if m.State == "ONLINE" {
				online++
				if m.Role == "PRIMARY" && !m.ReadOnly && !m.SuperReadOnly {
					writers++
				}
			}
		}
		add("no_writable_primary", writers == 0)
		add("no_quorum", online <= len(intent.Nodes)/2)
	}
	if failed || (complete && status.Healthy) {
		add("recovery_failed", failed)
	}
	return p
}

func (s *HAService) reportMGR(ctx context.Context, intent hadomain.TopologyIntent, status MGRManagementStatus, failed bool) {
	if s.alerts != nil {
		s.alerts.evaluatePayload(ctx, mgrHealthPayload(intent, status, failed))
	}
}

func (s *HAService) reconcileMGRIntent(ctx context.Context, intent hadomain.TopologyIntent) error {
	status, _, err := s.collectMGRManagementStatus(ctx, intent.ClusterID)
	s.reportMGR(ctx, intent, status, false)
	if err != nil {
		return err
	}
	if !mgrMembersMatch(intent, status) {
		for _, m := range status.Members {
			if !m.Reachable {
				return fmt.Errorf("MGR 探测失败 %s:%d (%s)", m.IP, m.Port, m.Error)
			}
		}
		return errors.New("MGR 探测不完整或成员与配置不符")
	}
	if status.Healthy {
		return nil
	}
	if !mgrCanReboot(intent, status) {
		return errors.New("MGR 未满足全组离线、只读且回放完成条件")
	}
	stage := "获取恢复锁"
	err = s.withMGRManagementLock(ctx, intent.ClusterID, "automatic_complete_outage_recovery", func(op context.Context) error {
		stage = "复核自动切换策略"
		policy, e := s.repo.GetFailoverPolicy(op, intent.ClusterID)
		if e != nil {
			return e
		}
		if !policy.AutoFailoverEnabled {
			return errors.New("自动切换已禁用")
		}
		stage = "锁内复核成员"
		current, targets, e := s.collectMGRManagementStatus(op, intent.ClusterID)
		if e != nil {
			return e
		}
		if current.Healthy && mgrMembersMatch(intent, current) {
			return nil
		}
		if !mgrCanReboot(intent, current) {
			return errors.New("MGR 成员状态已变化")
		}
		user, pass := s.architectureManagementAccount(op)
		name := strconv.Quote(safeMGRClusterName(intent.ClusterID))
		script := "dba.rebootClusterFromCompleteOutage(" + name + ",{dryRun:true});dba.rebootClusterFromCompleteOutage(" + name + ");"
		stage = "MySQL Shell 预检与全组恢复"
		if e = s.runAutomaticReboot(op, targets, intent.PrimaryMachineID, user, pass, script); e != nil {
			return e
		}
		stage = "复核全部成员、唯一可写主节点和回放队列"
		verify, cancel := context.WithTimeout(op, 2*time.Minute)
		defer cancel()
		for {
			refreshed, _, e := s.collectMGRManagementStatus(verify, intent.ClusterID)
			if e == nil && mgrMembersMatch(intent, refreshed) && refreshed.Healthy {
				return nil
			}
			select {
			case <-verify.Done():
				return verify.Err()
			case <-time.After(2 * time.Second):
			}
		}
	})
	latest, _, _ := s.collectMGRManagementStatus(ctx, intent.ClusterID)
	s.reportMGR(ctx, intent, latest, err != nil)
	if err != nil {
		return fmt.Errorf("MGR 自动恢复未完成，阶段 %s", stage)
	}
	return nil
}

// Prefer an attached agent. With no task channel, use only a registered
// member with a trusted SSH host key. Never retry a submitted reboot.
func (s *HAService) runAutomaticReboot(ctx context.Context, targets []mgrClusterTarget, preferred, user, pass, script string) error {
	for i, t := range targets {
		if t.machine.ID == preferred {
			targets[0], targets[i] = targets[i], targets[0]
			break
		}
	}
	for _, t := range targets {
		if ready, _ := s.tasks.MachineAgentReady(t.machine.ID); ready {
			_, _, err := s.runMGRTask(ctx, t.machine, "mgr_automatic_complete_outage_recovery", "自动恢复 MGR 全组停机", mysqlShellMGRCommand(user, pass, t.instance.Port, script), 10*time.Minute)
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	const bin = "/opt/gmha/mysql-shell/current/bin/mysqlsh"
	for _, t := range targets {
		m := t.machine
		if net.ParseIP(m.IP) == nil || m.SSHUser == "" || m.SSHPort <= 0 {
			continue
		}
		args := []string{"-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=4", "-p", strconv.Itoa(m.SSHPort), "-l", m.SSHUser, m.IP}
		if exec.CommandContext(ctx, "ssh", append(args, "test -x "+bin)...).Run() != nil {
			continue
		}
		uri := url.User(user).String() + "@127.0.0.1:" + strconv.Itoa(t.instance.Port)
		cmd := exec.CommandContext(ctx, "ssh", append(args, bin+" --js --uri "+shellQuote(uri)+" --passwords-from-stdin --execute "+shellQuote(script))...)
		cmd.Stdin = strings.NewReader(pass + "\n")
		return cmd.Run()
	}
	return errors.New("无可用 Agent 或已信任的 SSH 执行节点")
}

func (s *HAService) reconcileAsyncIntent(ctx context.Context, intent hadomain.TopologyIntent) error {
	machines, err := s.machines.List(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]machinedomain.Machine, len(machines))
	for _, machine := range machines {
		if machine.Cluster == intent.ClusterID {
			byID[machine.ID] = machine
		}
	}
	if intent.Architecture == hadomain.ArchitectureMasterSlave {
		if handled, e := s.checkAsyncPrimary(ctx, intent, byID); handled {
			return e
		}
	}
	username, password := s.architectureManagementAccount(ctx)
	nodeByID := make(map[string]hadomain.ArchitectureNodeRequest, len(intent.Nodes))
	for _, node := range intent.Nodes {
		nodeByID[node.MachineID] = node
	}
	for _, node := range intent.Nodes {
		if strings.TrimSpace(node.SourceMachineID) == "" {
			continue
		}
		target, source := byID[node.MachineID], byID[node.SourceMachineID]
		if target.ID == "" || source.ID == "" {
			return errors.New("desired async topology references a missing machine")
		}
		port := node.Port
		if port <= 0 {
			port = 3306
		}
		sourcePort := nodeByID[node.SourceMachineID].Port
		if sourcePort <= 0 {
			sourcePort = 3306
		}
		if intent.Architecture == hadomain.ArchitectureMasterSlave && s.asyncChannelHealthy(ctx, target.IP, port, source.IP, sourcePort, node.DelaySeconds) {
			continue
		}
		command := asyncReplicationRecoveryCommand(username, password, port, source.IP, sourcePort, node.DelaySeconds)
		if _, _, err := s.runMGRTask(ctx, target, "async_replication_restart_recovery", "恢复并校验 MySQL 复制链路", command, 4*time.Minute); err != nil {
			return err
		}
	}
	return nil
}

func asyncReplicationRecoveryCommand(username, password string, port int, sourceIP string, sourcePort int, expectedDelay int) string {
	client := mysqlMGRClient(username, password, port)
	status := client + " --execute='SHOW REPLICA STATUS\\G' 2>/dev/null || " + client + " --execute='SHOW SLAVE STATUS\\G' 2>/dev/null"
	gtidSQL := "SELECT IF(GTID_SUBSET(COALESCE((SELECT RECEIVED_TRANSACTION_SET FROM performance_schema.replication_connection_status LIMIT 1),''),@@GLOBAL.gtid_executed),'YES','NO')"
	successCheck := "[ \"$lag\" = 0 ] && [ \"$applied\" = YES ]"
	successMarker := "ASYNC_REPLICATION_CONSISTENT"
	if expectedDelay > 0 {
		successCheck = "[ \"$configured_delay\" = " + strconv.Itoa(expectedDelay) + " ]"
		successMarker = "ASYNC_REPLICATION_DELAYED_HEALTHY"
	}
	return "set -eu; out=$(" + status + "); [ -n \"$out\" ] || { echo 'replication metadata is missing; refusing to rebuild without credentials' >&2; exit 78; }; " +
		"actual_host=$(printf '%s\\n' \"$out\" | awk -F': ' '/(Source_Host|Master_Host):/ {print $2; exit}'); " +
		"actual_port=$(printf '%s\\n' \"$out\" | awk -F': ' '/(Source_Port|Master_Port):/ {print $2; exit}'); " +
		"[ \"$actual_host\" = " + shellQuote(sourceIP) + " ] && [ \"$actual_port\" = " + strconv.Itoa(sourcePort) + " ] || { echo 'replication source differs from durable topology; refusing automatic start' >&2; exit 79; }; " +
		"(" + client + " --execute='START REPLICA' >/dev/null 2>&1 || " + client + " --execute='START SLAVE' >/dev/null 2>&1 || true); " +
		"for i in $(seq 1 120); do out=$(" + status + "); io=$(printf '%s\\n' \"$out\" | awk -F': ' '/(Replica_IO_Running|Slave_IO_Running):/ {print $2; exit}'); sql=$(printf '%s\\n' \"$out\" | awk -F': ' '/(Replica_SQL_Running|Slave_SQL_Running):/ {print $2; exit}'); lag=$(printf '%s\\n' \"$out\" | awk -F': ' '/Seconds_Behind_(Source|Master):/ {print $2; exit}'); configured_delay=$(printf '%s\\n' \"$out\" | awk -F': ' '/SQL_Delay:/ {print $2; exit}'); last_error=$(printf '%s\\n' \"$out\" | awk -F': ' '/Last_(IO|SQL)_Error:/ && length($2)>0 {print $2; exit}'); applied=$(" + client + " --batch --raw --skip-column-names --execute=" + shellQuote(gtidSQL) + " 2>/dev/null || true); [ \"$io\" = Yes ] && [ \"$sql\" = Yes ] && [ -z \"$last_error\" ] && " + successCheck + " && { echo " + successMarker + "; exit 0; }; sleep 1; done; echo 'replication consistency verification timed out' >&2; exit 1"
}
