package app

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	airuntime "gmha/internal/ai/runtime"
	alertdomain "gmha/internal/domain/alert"
)

var errAIReadTarget = errors.New("未找到已纳管的目标")

func aiResourceIndex(ops map[string]any, key string) map[string]map[string]any {
	rows, _ := ops[key].([]map[string]any)
	index := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		if id, _ := row["id"].(string); id != "" {
			index[id] = row
		}
	}
	return index
}

// Scheduled investigations run under the Manager. HTTP investigations inherit
// the caller's module grants. No reader accepts arbitrary SQL, URLs or commands.
func (s *AIService) aiReaders(ctx context.Context, ops map[string]any) []airuntime.Reader {
	permission, _ := ctx.Value(aiPermissionKey{}).(func(string) bool)
	allowed := func(module string) bool { return permission == nil || permission(module+".manage") }
	clusters, machines := aiResourceIndex(ops, "clusters"), aiResourceIndex(ops, "machines")
	var readers []airuntime.Reader
	clusterReader := func(name, label string, read func(context.Context, string, map[string]any) (any, error)) {
		readers = append(readers, airuntime.Reader{Name: name, Description: label, Target: "已纳管集群的完整 ID", Read: func(ctx context.Context, id string) (any, error) {
			row, ok := clusters[id]
			if !ok {
				return nil, errAIReadTarget
			}
			return read(ctx, id, row)
		}})
	}
	if allowed("clusters") {
		clusterReader("vip_status", "查询业务 VIP 持有者快照", func(_ context.Context, _ string, c map[string]any) (any, error) {
			return map[string]any{"snapshot_at": ops["generated_at"], "vips": c["business_vips"]}, nil
		})
		if allowed("database") {
			clusterReader("cluster_topology", "查询集群复制拓扑快照", func(_ context.Context, _ string, c map[string]any) (any, error) {
				return map[string]any{"snapshot_at": ops["generated_at"], "architecture": c["architecture"], "instances": c["mysql_instances"]}, nil
			})
			if s.ha != nil {
				clusterReader("topology_intent", "查询已配置的目标拓扑和选举优先级，非实时状态", func(ctx context.Context, id string, _ map[string]any) (any, error) {
					intent, found, err := s.ha.GetTopologyIntent(ctx, id)
					if err != nil {
						return nil, err
					}
					if !found {
						return map[string]bool{"configured": false}, nil
					}
					return intent, nil
				})
				clusterReader("mysql_live_roles", "实时核对各实例只读开关及 MGR 成员角色（最多 9 个实例）", func(ctx context.Context, id string, c map[string]any) (any, error) {
					instances, _ := c["mysql_instances"].([]map[string]any)
					if len(instances) == 0 || len(instances) > 9 {
						return nil, errAIReadTarget
					}
					rows := make([]map[string]any, 0, len(instances))
					for _, instance := range instances {
						machineID, _ := instance["machine_id"].(string)
						machine := machines[machineID]
						ip, _ := machine["ip"].(string)
						port, _ := instance["port"].(int)
						if machine["cluster"] != id || net.ParseIP(ip) == nil || port < 1 || port > 65535 {
							return nil, errAIReadTarget
						}
						row := s.aiLiveRole(ctx, ip, port)
						row["machine_id"], row["port"] = machineID, port
						rows = append(rows, row)
					}
					return rows, nil
				})
			}
		}
		if s.backup != nil {
			clusterReader("backup_history", "查询最近 10 次备份结果", func(ctx context.Context, id string, _ map[string]any) (any, error) {
				runs, err := s.backup.ListRuns(ctx, id, 10)
				rows := []map[string]any{}
				for _, r := range runs {
					rows = append(rows, map[string]any{"id": r.ID, "machine_id": r.MachineID, "port": r.Port, "type": r.BackupType, "status": r.Status, "created_at": r.CreatedAt})
				}
				return rows, err
			})
		}
		if allowed("alerts") && s.alerts != nil {
			clusterReader("alert_history", "查询最近 20 条告警及恢复状态", func(ctx context.Context, id string, _ map[string]any) (any, error) {
				events, err := s.alerts.ListEvents(ctx, alertdomain.EventFilter{ClusterID: id, Limit: 20})
				rows := []map[string]any{}
				for _, e := range events {
					if e.ClusterID == id {
						rows = append(rows, map[string]any{"id": e.ID, "metric": e.Metric, "machine_id": e.MachineID, "status": e.Status, "severity": e.Severity, "last_seen_at": e.LastSeenAt, "occurrences": e.OccurrenceCount, "value": e.Value, "threshold": e.Threshold})
					}
				}
				return rows, err
			})
		}
	}
	if s.tasks != nil && allowed("tasks") {
		readers = append(readers, airuntime.Reader{Name: "recent_tasks", Description: "查询平台最近 10 个任务及状态", Read: func(ctx context.Context, _ string) (any, error) {
			page, err := s.tasks.ListTaskPage(ctx, TaskListQuery{Limit: 10})
			rows := []map[string]any{}
			for _, t := range page.Items {
				rows = append(rows, map[string]any{"id": t.ID, "type": t.Type, "machine_id": t.MachineID, "status": t.Status, "created_at": t.CreatedAt})
			}
			return rows, err
		}})
	}
	if s.machines != nil && allowed("resources") {
		readers = append(readers, airuntime.Reader{Name: "machine_health", Description: "查询主机心跳和最新数值指标", Target: "机器 ID", Read: func(ctx context.Context, id string) (any, error) {
			if machines[id] == nil {
				return nil, errAIReadTarget
			}
			v, err := s.machines.GetMachineDynamicMetrics(ctx, id)
			if err != nil || v.MachineID != id {
				return nil, errAIReadTarget
			}
			return aiNumericMetrics(v), nil
		}})
	}
	if s.machines != nil && allowed("database") {
		readers = append(readers, airuntime.Reader{Name: "mysql_metrics", Description: "查询 MySQL 最新数值指标", Target: "机器 ID:端口", Read: func(ctx context.Context, id string) (any, error) {
			instances, _ := ops["mysql_instances"].([]map[string]any)
			for _, i := range instances {
				mid, _ := i["machine_id"].(string)
				port, _ := i["port"].(int)
				ip, _ := machines[mid]["ip"].(string)
				if ip != "" && port > 0 && mid+":"+strconv.Itoa(port) == id {
					v, err := s.machines.GetMySQLDynamicMetrics(ctx, net.JoinHostPort(ip, strconv.Itoa(port)))
					if err != nil || v.MachineID != mid {
						return nil, errAIReadTarget
					}
					return aiNumericMetrics(v), nil
				}
			}
			return nil, errAIReadTarget
		}})
	}
	return readers
}

func aiNumericMetrics(v DynamicMetricsView) map[string]any {
	rows := []map[string]any{}
	for _, m := range v.Metrics {
		if n, ok := metricNumber(m.Value); ok && m.Success {
			rows = append(rows, map[string]any{"name": m.Name, "value": n, "at": m.CollectedAt})
		}
	}
	return map[string]any{"heartbeat": v.HeartbeatState, "last_heartbeat_at": v.LastHeartbeatAt, "metrics": rows[:min(60, len(rows))], "truncated": len(rows) > 60}
}

func (s *AIService) aiLiveRole(ctx context.Context, ip string, port int) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	row := map[string]any{"probe": "unavailable", "sample_at": time.Now().UTC()}
	db, err := s.ha.asyncDB(ctx, ip, port)
	if err != nil {
		return row
	}
	defer db.Close()
	var ro, sro int
	if db.QueryRowContext(ctx, "SELECT @@GLOBAL.read_only, @@GLOBAL.super_read_only").Scan(&ro, &sro) != nil {
		return row
	}
	row["probe"], row["read_only"], row["super_read_only"] = "ok", ro, sro
	var state, role string
	row["mgr_state"] = "unknown"
	if db.QueryRowContext(ctx, "SELECT MEMBER_STATE, MEMBER_ROLE FROM performance_schema.replication_group_members WHERE MEMBER_ID=@@server_uuid").Scan(&state, &role) == nil {
		row["mgr_state"], row["mgr_role"] = state, role
	}
	return row
}
