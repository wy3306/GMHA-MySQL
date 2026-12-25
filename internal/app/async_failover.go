package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	dyn "gmha/internal/domain/dynamic"
	ha "gmha/internal/domain/ha"
	hb "gmha/internal/domain/heartbeat"
	machine "gmha/internal/domain/machine"
	diag "gmha/internal/domain/sqldiagnostic"
	mysqlapp "gmha/internal/mysql"
)

type asyncNode struct {
	ha.ArchitectureNodeRequest
	host               string
	db                 *sql.DB
	uuid, executed     string
	ro, super, offline bool
}

func (s *HAService) asyncDB(ctx context.Context, ip string, port int) (*sql.DB, error) {
	user, pass := s.architectureManagementAccount(ctx)
	return (mysqlapp.DiagnosticClient{ConnectTimeout: 3 * time.Second}).Open(diag.Instance{MachineIP: ip, Port: port}, mysqlapp.DiagnosticCredential{Username: user, Password: pass})
}

func (s *HAService) asyncAlarm(ctx context.Context, id string, bad bool) {
	if s.alerts == nil {
		return
	}
	v := 0.
	if bad {
		v = 1
	}
	now := time.Now().UTC()
	s.alerts.evaluatePayload(ctx, hb.HeartbeatPayload{MachineID: "async/" + id, MachineName: id, ClusterID: id, SentAt: now, Metrics: []dyn.MetricResult{{Name: "mysql_async_primary_unavailable", Value: v, Success: true, CollectedAt: now, Labels: map[string]string{"metric_scope": "mysql", "cluster": id}}}})
}

// The old primary must come back isolated. A failed ping cannot establish
// either fencing or the final committed GTID set.
func (s *HAService) checkAsyncPrimary(ctx context.Context, i ha.TopologyIntent, machines map[string]machine.Machine) (bool, error) {
	for _, n := range i.Nodes {
		if n.MachineID != i.PrimaryMachineID || machines[n.MachineID].ID == "" {
			continue
		}
		if n.Port == 0 {
			n.Port = 3306
		}
		db, e := s.asyncDB(ctx, machines[n.MachineID].IP, n.Port)
		var ro, super, offline bool
		if e == nil {
			defer db.Close()
			e = db.QueryRowContext(ctx, "SELECT @@global.read_only,@@global.super_read_only,@@global.offline_mode").Scan(&ro, &super, &offline)
		}
		bad := e != nil || ro || super || offline
		s.asyncAlarm(ctx, i.ClusterID, bad)
		if !bad {
			return false, nil
		}
		if e != nil {
			return true, errors.New("主库探测失败，无法确认隔离和最终 GTID，禁止提升")
		}
		if !ro || !super || !offline || i.ClusterID == "" || os.Getenv("GMHA_FENCED_FAILOVER_CLUSTER") != i.ClusterID {
			return true, errors.New("主库不可写，未满足自动切换授权或隔离条件")
		}
		result, e := s.StartFailover(ctx, i.ClusterID)
		if e != nil {
			return true, e
		}
		if result.Status != ha.FailoverStatusDone {
			return true, errors.New(result.Reason)
		}
		s.asyncAlarm(ctx, i.ClusterID, false)
		return true, nil
	}
	return false, nil
}

func (n *asyncNode) snapshot(ctx context.Context) error {
	var ready bool
	err := n.db.QueryRowContext(ctx, `SELECT @@server_uuid,@@global.gtid_executed,@@global.read_only,@@global.super_read_only,@@global.offline_mode,
 @@global.gtid_mode='ON' AND @@global.log_bin AND @@global.log_replica_updates AND @@global.persisted_globals_load AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_group_members WHERE member_state='ONLINE')`).Scan(&n.uuid, &n.executed, &n.ro, &n.super, &n.offline, &ready)
	if err != nil {
		return err
	}
	if !ready || !n.ro || !n.super || n.executed == "" || n.uuid == "" {
		return errors.New("要求所有节点只读、GTID 非空且支持级联复制")
	}
	return nil
}

func (n *asyncNode) fenced(ctx context.Context) error {
	var ok bool
	if err := n.db.QueryRowContext(ctx, `SELECT @@global.offline_mode AND @@global.read_only AND @@global.super_read_only AND @@global.gtid_executed=? AND @@server_uuid=?
 AND (SELECT COUNT(*) FROM performance_schema.persisted_variables WHERE VARIABLE_NAME IN ('offline_mode','super_read_only') AND VARIABLE_VALUE IN ('ON','1'))=2
 AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_connection_configuration)
 AND NOT EXISTS(SELECT 1 FROM information_schema.innodb_trx WHERE trx_rows_modified>0)`, n.executed, n.uuid).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("旧主未持久隔离、GTID 变化或仍有写事务")
	}
	return nil
}

func (n *asyncNode) follows(ctx context.Context, source *asyncNode, user string) error {
	var ok bool
	err := n.db.QueryRowContext(ctx, `SELECT COUNT(*)=1 AND COALESCE(MAX(c.CHANNEL_NAME='' AND c.HOST=? AND c.PORT=? AND c.USER=? AND c.AUTO_POSITION=1 AND r.SOURCE_UUID=? AND r.SERVICE_STATE='ON' AND a.SERVICE_STATE='ON' AND r.LAST_ERROR_NUMBER=0 AND d.DESIRED_DELAY=0 AND GTID_SUBSET(r.RECEIVED_TRANSACTION_SET,@@global.gtid_executed)),0)
 AND GTID_SUBSET(?,@@global.gtid_executed) AND GTID_SUBSET(@@global.gtid_executed,?)
 AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_applier_status_by_worker WHERE LAST_ERROR_NUMBER<>0)
 AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_applier_filters)
 AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_applier_global_filters)
 FROM performance_schema.replication_connection_configuration c JOIN performance_schema.replication_connection_status r USING(CHANNEL_NAME) JOIN performance_schema.replication_applier_status a USING(CHANNEL_NAME) JOIN performance_schema.replication_applier_configuration d USING(CHANNEL_NAME)`, source.host, source.Port, user, source.uuid, source.executed, source.executed).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s 复制源、回放、过滤规则或 GTID 校验未通过", n.MachineID)
	}
	return nil
}

func (n *asyncNode) run(ctx context.Context, commands ...string) error {
	for _, q := range commands {
		if _, e := n.db.ExecContext(ctx, q); e != nil {
			return fmt.Errorf("%s 执行复制变更失败，停止切换并保留现场", n.MachineID)
		}
	}
	return nil
}

func (s *HAService) promoteFenced(ctx context.Context, event *ha.FailoverEvent) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	i, found, err := s.GetTopologyIntent(ctx, event.ClusterID)
	if err != nil || !found || i.Architecture != ha.ArchitectureMasterSlave || len(i.Nodes) < 3 || i.ClusterID != event.ClusterID {
		return errors.New("仅支持已登记的一主多从拓扑")
	}
	vips, e := s.repo.ListVIPConfigs(ctx, i.ClusterID)
	if e != nil || len(vips) > 0 {
		return errors.New("无法排除 VIP 冲突，停止提升")
	}
	list, e := s.machines.List(ctx)
	if e != nil {
		return e
	}
	hosts := map[string]string{}
	for _, m := range list {
		if m.Cluster == i.ClusterID {
			hosts[m.ID] = m.IP
		}
	}
	user, pass := s.architectureManagementAccount(ctx)
	if strings.ContainsAny(user+pass, "\\\x00\r\n") {
		return errors.New("不支持包含转义字符的复制凭据")
	}
	if len(pass) > 32 {
		return errors.New("复制密码超出 MySQL 限制")
	}
	var old, winner *asyncNode
	var nodes []*asyncNode
	seen := map[string]bool{}
	for _, spec := range i.Nodes {
		ip := hosts[spec.MachineID]
		if ip == "" || strings.ContainsAny(ip, "\\\x00\r\n") || spec.DelaySeconds != 0 {
			return errors.New("缺少成员或配置了延迟复制")
		}
		if spec.Port == 0 {
			spec.Port = 3306
		}
		db, e := s.asyncDB(ctx, ip, spec.Port)
		if e != nil {
			return e
		}
		defer db.Close()
		n := &asyncNode{ArchitectureNodeRequest: spec, host: ip, db: db}
		if e = n.snapshot(ctx); e != nil {
			return e
		}
		if seen[n.uuid] {
			return errors.New("重复成员 UUID")
		}
		seen[n.uuid] = true
		nodes = append(nodes, n)
		if n.MachineID == i.PrimaryMachineID && n.SourceMachineID == "" && n.Role == "M" {
			old = n
			continue
		}
		if n.Role != "S" || n.SourceMachineID != i.PrimaryMachineID {
			return errors.New("拒绝切换非星型复制")
		}
		if n.ElectionPriority > 0 && (winner == nil || n.ElectionPriority > winner.ElectionPriority) {
			winner = n
		}
	}
	if old == nil || winner == nil {
		return errors.New("缺少旧主或合格候选")
	}
	if e = old.fenced(ctx); e != nil {
		return e
	}
	event.OldMasterFenced = true
	event.OldMasterMachineID = old.MachineID
	event.OldMasterIP = old.host
	for _, n := range nodes {
		if n != old {
			if n.offline {
				return errors.New("候选或从库处于离线模式")
			}
			if e = n.follows(ctx, old, user); e != nil {
				return e
			}
		}
	}
	event.Reason = "所有节点 GTID 一致，开始调整复制源"
	event.Status = ha.FailoverStatusRepointReplicas
	event.FirstCandidateMachineID = winner.MachineID
	if e = s.repo.SaveFailoverEvent(ctx, *event); e != nil {
		return e
	}
	if e = winner.run(ctx, "STOP REPLICA"); e != nil {
		return e
	}
	if e = old.fenced(ctx); e != nil {
		return e
	}
	// Keep every member read-only while rebuilding the star. Never issue
	// RESET MASTER or discard the old primary's transaction history.
	change := fmt.Sprintf("CHANGE REPLICATION SOURCE TO SOURCE_HOST=%s,SOURCE_PORT=%d,SOURCE_AUTO_POSITION=1", sqlLiteral(winner.host), winner.Port)
	for _, n := range nodes {
		if n == old || n == winner {
			continue
		}
		if e = n.run(ctx, "STOP REPLICA", change, "START REPLICA"); e != nil {
			return e
		}
	}
	if e = old.fenced(ctx); e != nil {
		return e
	}
	if e = old.run(ctx, change+",SOURCE_USER="+sqlLiteral(user)+",SOURCE_PASSWORD="+sqlLiteral(pass)+",GET_SOURCE_PUBLIC_KEY=1", "START REPLICA"); e != nil {
		return e
	}
	if e = winner.run(ctx, "RESET REPLICA ALL"); e != nil {
		return e
	}
	for _, n := range nodes {
		if n == winner {
			continue
		}
		for {
			if e = n.snapshot(ctx); e != nil {
				return e
			}
			if n == old {
				if !n.offline {
					return errors.New("旧主隔离失效")
				}

			}
			if e = n.follows(ctx, winner, user); e == nil {
				break
			}
			select {
			case <-ctx.Done():
				return e
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	if e = winner.snapshot(ctx); e != nil {
		return e
	}
	if winner.offline || winner.executed != old.executed {
		return errors.New("候选节点状态变化，禁止开放写入")
	}
	next := i
	next.Nodes = append([]ha.ArchitectureNodeRequest(nil), i.Nodes...)
	next.PrimaryMachineID = winner.MachineID
	for k := range next.Nodes {
		n := &next.Nodes[k]
		n.Role = "S"
		n.SourceMachineID = winner.MachineID
		if n.MachineID == winner.MachineID {
			n.Role = "M"
			n.SourceMachineID = ""
		}
	}
	if e = s.SaveTopologyIntent(ctx, next); e != nil {
		return e
	}
	if e = old.run(ctx, "SET PERSIST offline_mode=OFF"); e != nil {
		return e
	}
	if e = winner.run(ctx, "SET PERSIST super_read_only=OFF", "SET PERSIST read_only=OFF"); e != nil {
		return e
	}
	var writable bool
	if e = winner.db.QueryRowContext(ctx, "SELECT NOT (@@global.read_only OR @@global.super_read_only OR @@global.offline_mode)").Scan(&writable); e != nil || !writable {
		return errors.New("提升后写状态验证失败")
	}
	event.FinalNewMasterMachineID = winner.MachineID
	event.FinalNewMasterIP = winner.host
	return nil
}

// A healthy running channel needs no agent task. Only the existing recovery
// path may attempt a restart when the direct observation cannot prove health.
func (s *HAService) asyncChannelHealthy(ctx context.Context, ip string, port int, source string, sourcePort, delay int) bool {
	db, e := s.asyncDB(ctx, ip, port)
	if e != nil {
		return false
	}
	defer db.Close()
	var ok bool
	e = db.QueryRowContext(ctx, `SELECT COUNT(*)=1 AND COALESCE(MAX(c.CHANNEL_NAME='' AND c.HOST=? AND c.PORT=? AND r.SERVICE_STATE='ON' AND a.SERVICE_STATE='ON' AND r.LAST_ERROR_NUMBER=0 AND d.DESIRED_DELAY=? AND (d.DESIRED_DELAY>0 OR GTID_SUBSET(r.RECEIVED_TRANSACTION_SET,@@global.gtid_executed))),0)
 AND @@global.read_only AND @@global.super_read_only
 AND NOT EXISTS(SELECT 1 FROM performance_schema.replication_applier_status_by_worker WHERE LAST_ERROR_NUMBER<>0)
 FROM performance_schema.replication_connection_configuration c JOIN performance_schema.replication_connection_status r USING(CHANNEL_NAME) JOIN performance_schema.replication_applier_status a USING(CHANNEL_NAME) JOIN performance_schema.replication_applier_configuration d USING(CHANNEL_NAME)`, source, sourcePort, delay).Scan(&ok)
	return e == nil && ok
}
