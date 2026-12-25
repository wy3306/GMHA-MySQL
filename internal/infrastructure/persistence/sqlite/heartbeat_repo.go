package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	hbdomain "gmha/internal/domain/heartbeat"
)

const (
	metricHistoryRetention = 7 * 24 * time.Hour
	metricCleanupBatchSize = 1000
)

// HeartbeatRepository 是心跳状态的 SQLite 仓储实现。
type HeartbeatRepository struct {
	recent *recentTrends
	db     *DB
}

func NewHeartbeatRepository(db *DB) *HeartbeatRepository {
	return &HeartbeatRepository{db: db}
}

func (r *HeartbeatRepository) Migrate() error {
	_, err := r.db.Exec(`
		create table if not exists agent_latest_status (
			agent_id text primary key,
			machine_id text not null,
			cluster_id text not null default '',
			hostname text not null,
			version text not null,
			current_state text not null,
			overall_health text not null,
			last_heartbeat_at text not null,
			last_healthy_at text,
			last_state_change_at text not null,
			last_seq integer not null default 0,
			last_boot_id text not null default '',
			consecutive_misses integer not null default 0,
			consecutive_bad_checks integer not null default 0,
			last_error_summary text not null default '',
			checks_json text not null default '[]',
			metrics_json text not null default '[]',
			updated_at text not null
		);
		create index if not exists idx_agent_latest_status_state on agent_latest_status(current_state);
		create index if not exists idx_agent_latest_status_cluster on agent_latest_status(cluster_id);
		create table if not exists agent_event_log (
			id text primary key,
			agent_id text not null,
			machine_id text not null,
			event_type text not null,
			prev_state text not null default '',
			new_state text not null default '',
			reason text not null,
			heartbeat_seq integer not null default 0,
			payload_json text not null,
			created_at text not null
		);
		create index if not exists idx_agent_event_log_agent_time on agent_event_log(agent_id, created_at desc);
		create table if not exists agent_metric_snapshot (
			id integer primary key autoincrement,
			agent_id text not null,
			machine_id text not null,
			cluster_id text not null default '',
			is_abnormal integer not null default 0,
			metrics_json text not null default '[]',
			collected_at text not null
		);
		create index if not exists idx_agent_metric_snapshot_cluster_time on agent_metric_snapshot(cluster_id, collected_at desc);
		create index if not exists idx_agent_metric_snapshot_machine_time on agent_metric_snapshot(machine_id, collected_at desc);
		create table if not exists performance_metric_sample (
			id integer primary key autoincrement,
			sample_key varchar(128) not null,
			agent_id varchar(191) not null,
			machine_id varchar(191) not null,
			cluster_id varchar(191) not null default '',
			scope varchar(32) not null,
			category varchar(64) not null default '',
			metric_name varchar(191) not null,
			instance varchar(191) not null default '',
			labels_json text not null default '{}',
			value_type varchar(32) not null default '',
			numeric_value real,
			value_json text not null default 'null',
			success integer not null default 1,
			heartbeat_abnormal integer not null default 0,
			error text not null default '',
			collected_at varchar(64) not null
		);
		create unique index if not exists idx_performance_metric_sample_key on performance_metric_sample(sample_key);
		create index if not exists idx_performance_metric_cluster_name_time on performance_metric_sample(cluster_id, metric_name, collected_at desc);
		create index if not exists idx_performance_metric_machine_name_time on performance_metric_sample(machine_id, metric_name, collected_at desc);
		create index if not exists idx_performance_metric_instance_name_time on performance_metric_sample(instance, metric_name, collected_at desc);
	`)
	_, _ = r.db.Exec(`alter table agent_latest_status add column metrics_json text not null default '[]'`)
	_, _ = r.db.Exec(`alter table agent_metric_snapshot add column is_abnormal integer not null default 0`)
	_, _ = r.db.Exec(`alter table performance_metric_sample add column heartbeat_abnormal integer not null default 0`)
	if err == nil && r.db.dialect == DialectSQLite {
		// While healthy, latest itself is the last normal report. Copy it only
		// when it is about to be overwritten by a fault or a timeout.
		_, err = r.db.Exec(`
		create table if not exists agent_last_normal as select * from agent_latest_status where 0;
		create unique index if not exists idx_last_normal_agent on agent_last_normal(agent_id);
		create trigger if not exists gmha_save_normal before update on agent_latest_status
		when old.current_state='ONLINE' and old.overall_health='HEALTHY'
		and (new.current_state!='ONLINE' or new.overall_health!='HEALTHY'
		or exists(select 1 from json_each(new.checks_json) where value->>'status' is not 'OK')
		or exists(select 1 from json_each(new.metrics_json) where value->>'success' is not 1))
		and not exists(select 1 from json_each(old.checks_json) where value->>'status' is not 'OK')
		and not exists(select 1 from json_each(old.metrics_json) where value->>'success' is not 1)
		begin
		insert into agent_last_normal select * from agent_latest_status where agent_id=old.agent_id
		on conflict(agent_id) do nothing;
		end;
		create trigger if not exists gmha_return_normal after update on agent_latest_status
		when new.current_state='ONLINE' and new.overall_health='HEALTHY'
		and exists(select 1 from agent_last_normal where agent_id=new.agent_id)
		and not exists(select 1 from json_each(new.checks_json) where value->>'status' is not 'OK')
		and not exists(select 1 from json_each(new.metrics_json) where value->>'success' is not 1)
		begin delete from agent_last_normal where agent_id=new.agent_id; end;
		create trigger if not exists gmha_delete_normal after delete on agent_latest_status
		begin delete from agent_last_normal where agent_id=old.agent_id; end;
		-- Before this migration a timeout left the last received metrics in latest.
		insert or ignore into agent_last_normal
		select * from agent_latest_status as l
		where current_state in ('SUSPECT','OFFLINE') and overall_health='HEALTHY'
		and unixepoch(last_healthy_at)=unixepoch(last_heartbeat_at)
		and not exists(select 1 from agent_last_normal where agent_id=l.agent_id)
		and not exists(select 1 from json_each(l.checks_json) where value->>'status' is not 'OK')
		and not exists(select 1 from json_each(l.metrics_json) where value->>'success' is not 1);
 `)
	}
	return err
}

// AppendMetricSnapshot only persists the heartbeat payload. Retention cleanup
// runs independently every two hours so persistence never performs maintenance
// work in the heartbeat request path.
func (r *HeartbeatRepository) AppendMetricSnapshot(ctx context.Context, item hbdomain.MetricSnapshot) error {
	if len(item.Metrics) == 0 {
		return nil
	}
	if r.recent != nil && !item.Abnormal {
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		r.recent.snapshots.add([]trendEntry{{machine: item.MachineID, cluster: item.ClusterID, at: item.CollectedAt, data: data}})
		return nil
	}
	metricsJSON, err := json.Marshal(item.Metrics)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `
		insert into agent_metric_snapshot (agent_id, machine_id, cluster_id, is_abnormal, metrics_json, collected_at)
		values (?, ?, ?, ?, ?, ?)
	`, item.AgentID, item.MachineID, item.ClusterID, boolInteger(item.Abnormal), string(metricsJSON), item.CollectedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (r *HeartbeatRepository) deleteExpiredMetricBatch(ctx context.Context, table, cutoff string) (int64, error) {
	var statement string
	switch table {
	case "agent_metric_snapshot":
		statement = `
			delete from agent_metric_snapshot where id in (
				select id from agent_metric_snapshot
				where collected_at < ? and is_abnormal = 0 order by id limit ?
			)`
	case "performance_metric_sample":
		statement = `
			delete from performance_metric_sample where id in (
				select id from performance_metric_sample
				where collected_at < ? and success = 1 and heartbeat_abnormal = 0 order by id limit ?
			)`
	default:
		return 0, errors.New("unsupported metric history table")
	}
	result, err := r.db.ExecContext(ctx, statement, cutoff, metricCleanupBatchSize)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CleanupMetricHistory removes expired normal samples in short transactions.
// Failed metrics and heartbeats marked abnormal are intentionally retained.
func (r *HeartbeatRepository) CleanupMetricHistory(ctx context.Context, before time.Time) (int64, error) {
	cutoff := before.UTC().Format(time.RFC3339Nano)
	var total int64
	for {
		snapshots, err := r.deleteExpiredMetricBatch(ctx, "agent_metric_snapshot", cutoff)
		if err != nil {
			return total, err
		}
		samples, err := r.deleteExpiredMetricBatch(ctx, "performance_metric_sample", cutoff)
		if err != nil {
			return total, err
		}
		total += snapshots + samples
		if snapshots == 0 && samples == 0 {
			return total, nil
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (r *HeartbeatRepository) AppendMetricSamples(ctx context.Context, items []hbdomain.MetricSample) error {
	if r.recent != nil {
		var err error
		items, err = r.recent.split(items)
		if err != nil {
			return err
		}
	}
	if len(items) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range items {
		labelsJSON, marshalErr := json.Marshal(item.Labels)
		if marshalErr != nil {
			return marshalErr
		}
		valueJSON, marshalErr := json.Marshal(item.Value)
		if marshalErr != nil {
			return marshalErr
		}
		var numeric any
		if item.NumericValue != nil {
			numeric = *item.NumericValue
		}
		if _, err := tx.ExecContext(ctx, `
			insert into performance_metric_sample (
				sample_key, agent_id, machine_id, cluster_id, scope, category,
				metric_name, instance, labels_json, value_type, numeric_value,
				value_json, success, heartbeat_abnormal, error, collected_at
			) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			on conflict(sample_key) do nothing
		`, metricSampleKey(item, string(labelsJSON)), item.AgentID, item.MachineID, item.ClusterID,
			item.Scope, item.Category, item.MetricName, item.Instance, string(labelsJSON),
			item.ValueType, numeric, string(valueJSON), boolInteger(item.Success), boolInteger(item.HeartbeatAbnormal), item.Error,
			item.CollectedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *HeartbeatRepository) ListMetricSamples(ctx context.Context, query hbdomain.MetricSampleQuery) ([]hbdomain.MetricSample, error) {
	limit := query.Limit
	if limit <= 0 || limit > 200000 {
		limit = 50000
	}
	var sqlText strings.Builder
	sqlText.WriteString(`
		select id, agent_id, machine_id, cluster_id, scope, category, metric_name,
			instance, labels_json, value_type, numeric_value, value_json, success,
			heartbeat_abnormal, error, collected_at
		from performance_metric_sample
		where cluster_id = ? and metric_name = ? and collected_at >= ? and collected_at <= ?
	`)
	args := []any{query.ClusterID, query.Metric, query.StartAt.UTC().Format(time.RFC3339Nano), query.EndAt.UTC().Format(time.RFC3339Nano)}
	if query.MachineID != "" {
		sqlText.WriteString(" and machine_id = ?")
		args = append(args, query.MachineID)
	}
	if query.Instance != "" {
		sqlText.WriteString(" and instance = ?")
		args = append(args, query.Instance)
	}
	sqlText.WriteString(" order by collected_at asc limit ?")
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]hbdomain.MetricSample, 0)
	for rows.Next() {
		var item hbdomain.MetricSample
		var labelsJSON, valueJSON, collectedAt string
		var numeric sql.NullFloat64
		var success, heartbeatAbnormal int
		if err := rows.Scan(&item.ID, &item.AgentID, &item.MachineID, &item.ClusterID,
			&item.Scope, &item.Category, &item.MetricName, &item.Instance, &labelsJSON,
			&item.ValueType, &numeric, &valueJSON, &success, &heartbeatAbnormal, &item.Error, &collectedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(labelsJSON), &item.Labels)
		_ = json.Unmarshal([]byte(valueJSON), &item.Value)
		if numeric.Valid {
			value := numeric.Float64
			item.NumericValue = &value
		}
		item.Success = success != 0
		item.HeartbeatAbnormal = heartbeatAbnormal != 0
		item.CollectedAt, _ = time.Parse(time.RFC3339Nano, collectedAt)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if r.recent != nil {
		return r.recent.mergeSamples(out, query, limit)
	}
	return out, nil
}

func metricSampleKey(item hbdomain.MetricSample, labelsJSON string) string {
	// Heartbeats can repeat a collector's most recent value until its own
	// interval elapses. A stable content identity makes persistence idempotent
	// without treating two genuinely distinct collection times as duplicates.
	source := strings.Join([]string{
		item.AgentID,
		item.MachineID,
		item.ClusterID,
		item.MetricName,
		item.Instance,
		item.ValueType,
		labelsJSON,
		item.CollectedAt.UTC().Format(time.RFC3339Nano),
	}, "\x00")
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

func boolInteger(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (r *HeartbeatRepository) ListMetricSnapshots(ctx context.Context, clusterID string, since time.Time, limit int) ([]hbdomain.MetricSnapshot, error) {
	if limit <= 0 || limit > 20000 {
		limit = 10000
	}
	rows, err := r.db.QueryContext(ctx, `
		select id, agent_id, machine_id, cluster_id, is_abnormal, metrics_json, collected_at
		from agent_metric_snapshot
		where cluster_id = ? and collected_at >= ?
		order by collected_at asc limit ?
	`, clusterID, since.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]hbdomain.MetricSnapshot, 0)
	for rows.Next() {
		var item hbdomain.MetricSnapshot
		var metricsJSON, collectedAt string
		var abnormal int
		if err := rows.Scan(&item.ID, &item.AgentID, &item.MachineID, &item.ClusterID, &abnormal, &metricsJSON, &collectedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(metricsJSON), &item.Metrics)
		item.Abnormal = abnormal != 0
		item.CollectedAt, _ = time.Parse(time.RFC3339Nano, collectedAt)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if r.recent != nil {
		return r.recent.mergeSnapshots(out, clusterID, since, time.Time{}, limit)
	}
	return out, nil
}

func (r *HeartbeatRepository) ListMetricSnapshotsRange(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]hbdomain.MetricSnapshot, error) {
	if limit <= 0 || limit > 20000 {
		limit = 10000
	}
	rows, err := r.db.QueryContext(ctx, `
		select id, agent_id, machine_id, cluster_id, is_abnormal, metrics_json, collected_at
		from (
			select id, agent_id, machine_id, cluster_id, is_abnormal, metrics_json, collected_at
			from agent_metric_snapshot
			where cluster_id = ? and collected_at >= ? and collected_at <= ?
			order by collected_at desc limit ?
		)
		order by collected_at asc
	`, clusterID, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]hbdomain.MetricSnapshot, 0)
	for rows.Next() {
		var item hbdomain.MetricSnapshot
		var metricsJSON, collectedAt string
		var abnormal int
		if err := rows.Scan(&item.ID, &item.AgentID, &item.MachineID, &item.ClusterID, &abnormal, &metricsJSON, &collectedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(metricsJSON), &item.Metrics)
		item.Abnormal = abnormal != 0
		item.CollectedAt, _ = time.Parse(time.RFC3339Nano, collectedAt)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if r.recent != nil {
		return r.recent.mergeSnapshots(out, clusterID, start, end, limit)
	}
	return out, nil
}

func (r *HeartbeatRepository) UpsertLatestStatus(ctx context.Context, item hbdomain.LatestStatus) error {
	checksJSON, err := json.Marshal(item.Checks)
	if err != nil {
		return err
	}
	metricsJSON, err := json.Marshal(item.Metrics)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `
		insert into agent_latest_status (
			agent_id, machine_id, cluster_id, hostname, version, current_state, overall_health,
			last_heartbeat_at, last_healthy_at, last_state_change_at, last_seq, last_boot_id,
			consecutive_misses, consecutive_bad_checks, last_error_summary, checks_json, metrics_json, updated_at
		) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict(agent_id) do update set
			machine_id = excluded.machine_id,
			cluster_id = excluded.cluster_id,
			hostname = excluded.hostname,
			version = excluded.version,
			current_state = excluded.current_state,
			overall_health = excluded.overall_health,
			last_heartbeat_at = excluded.last_heartbeat_at,
			last_healthy_at = excluded.last_healthy_at,
			last_state_change_at = excluded.last_state_change_at,
			last_seq = excluded.last_seq,
			last_boot_id = excluded.last_boot_id,
			consecutive_misses = excluded.consecutive_misses,
			consecutive_bad_checks = excluded.consecutive_bad_checks,
			last_error_summary = excluded.last_error_summary,
			checks_json = excluded.checks_json,
			metrics_json = excluded.metrics_json,
			updated_at = excluded.updated_at
	`,
		item.AgentID, item.MachineID, item.ClusterID, item.Hostname, item.Version, string(item.CurrentState), string(item.OverallHealth),
		item.LastHeartbeatAt.Format(time.RFC3339), formatNullableTime(item.LastHealthyAt), item.LastStateChangeAt.Format(time.RFC3339),
		item.LastSeq, item.LastBootID, item.ConsecutiveMisses, item.ConsecutiveBadChecks, item.LastErrorSummary, string(checksJSON), string(metricsJSON), item.UpdatedAt.Format(time.RFC3339),
	)
	return err
}

func (r *HeartbeatRepository) AppendEvent(ctx context.Context, item hbdomain.StateEvent) error {
	_, err := r.db.ExecContext(ctx, `
		insert into agent_event_log (
			id, agent_id, machine_id, event_type, prev_state, new_state, reason, heartbeat_seq, payload_json, created_at
		) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.ID, item.AgentID, item.MachineID, item.EventType, string(item.PrevState), string(item.NewState), item.Reason, item.HeartbeatSeq, item.PayloadJSON, item.CreatedAt.Format(time.RFC3339))
	return err
}

func (r *HeartbeatRepository) ListLatest(ctx context.Context) ([]hbdomain.LatestStatus, error) {
	rows, err := r.db.QueryContext(ctx, `
		select agent_id, machine_id, cluster_id, hostname, version, current_state, overall_health,
			last_heartbeat_at, last_healthy_at, last_state_change_at, last_seq, last_boot_id,
			consecutive_misses, consecutive_bad_checks, last_error_summary, checks_json, metrics_json, updated_at
		from agent_latest_status
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hbdomain.LatestStatus
	for rows.Next() {
		var item hbdomain.LatestStatus
		var state, health, lastHeartbeatAt, lastHealthyAt, lastStateChangeAt, checksJSON, metricsJSON, updatedAt string
		if err := rows.Scan(
			&item.AgentID, &item.MachineID, &item.ClusterID, &item.Hostname, &item.Version,
			&state, &health, &lastHeartbeatAt, &lastHealthyAt, &lastStateChangeAt,
			&item.LastSeq, &item.LastBootID, &item.ConsecutiveMisses, &item.ConsecutiveBadChecks,
			&item.LastErrorSummary, &checksJSON, &metricsJSON, &updatedAt,
		); err != nil {
			return nil, err
		}
		item.CurrentState = hbdomain.AgentState(state)
		item.OverallHealth = hbdomain.HealthLevel(health)
		item.LastHeartbeatAt, _ = time.Parse(time.RFC3339, lastHeartbeatAt)
		if lastHealthyAt != "" {
			t, _ := time.Parse(time.RFC3339, lastHealthyAt)
			item.LastHealthyAt = &t
		}
		item.LastStateChangeAt, _ = time.Parse(time.RFC3339, lastStateChangeAt)
		item.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
		_ = json.Unmarshal([]byte(checksJSON), &item.Checks)
		_ = json.Unmarshal([]byte(metricsJSON), &item.Metrics)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *HeartbeatRepository) DeleteLatestByMachineID(ctx context.Context, machineID string) error {
	_, err := r.db.ExecContext(ctx, `delete from agent_latest_status where machine_id = ?`, machineID)
	return err
}

func (r *HeartbeatRepository) DeleteByMachineID(ctx context.Context, machineID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `delete from agent_latest_status where machine_id = ?`, machineID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from agent_event_log where machine_id = ?`, machineID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from agent_metric_snapshot where machine_id = ?`, machineID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `delete from performance_metric_sample where machine_id = ?`, machineID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if r.recent != nil {
		r.recent.samples.forget(machineID)
		r.recent.snapshots.forget(machineID)
	}
	return nil
}
