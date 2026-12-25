package app

import (
	"context"
	"database/sql"
	"fmt"
	_ "github.com/go-sql-driver/mysql"
	ha "gmha/internal/domain/ha"
	machine "gmha/internal/domain/machine"
	task "gmha/internal/domain/task"
	mysqlapp "gmha/internal/mysql"
	"os"
	"testing"
	"time"
)

type drillStore struct {
	fakeHARepo
	MySQLAccountPresetRepository
	intent ha.TopologyIntent
}

func (r *drillStore) List(context.Context) ([]task.MySQLAccountSpec, error) {
	return []task.MySQLAccountSpec{{Role: "mha", Username: "mha", Password: os.Getenv("DRILL_PASS"), Enabled: true}}, nil
}
func (r *drillStore) GetFailoverPolicy(context.Context, string) (ha.FailoverPolicy, error) {
	return ha.FailoverPolicy{AutoFailoverEnabled: true, RequireOldMasterFence: true, SwitchStrategy: ha.DefaultSwitchStrategy}, nil
}
func (r *drillStore) SaveTopologyIntent(_ context.Context, i ha.TopologyIntent) error {
	r.intent = i
	return nil
}
func (r *drillStore) GetTopologyIntent(context.Context, string) (ha.TopologyIntent, bool, error) {
	return r.intent, true, nil
}
func (r *drillStore) ListTopologyIntents(context.Context) ([]ha.TopologyIntent, error) {
	return []ha.TopologyIntent{r.intent}, nil
}
func (r *drillStore) AcquireFailoverLock(context.Context, string, string, string, time.Duration) error {
	return nil
}
func (r *drillStore) ReleaseFailoverLock(context.Context, string, string) error { return nil }
func (r *drillStore) SaveFailoverEvent(_ context.Context, e ha.FailoverEvent) error {
	fmt.Println("event", e.Status, e.Reason)
	return nil
}

func TestDockerHADrill(t *testing.T) {
	pass := os.Getenv("DRILL_PASS")
	if pass == "" {
		t.Skip("run via scripts/ha-drill.sh")
	}
	t.Setenv("GMHA_FENCED_FAILOVER_CLUSTER", "drill")
	ctx := t.Context()
	for _, first := range []int{1, 4} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			name := func(i int) string { return fmt.Sprintf("n%d", i) }
			intent := ha.TopologyIntent{ClusterID: "drill", Architecture: ha.ArchitectureMasterSlave, PrimaryMachineID: name(first)}
			if first == 1 {
				intent.Architecture = ha.ArchitectureMGRRouter
				intent.MGRGroupName = "ad1b1710-28fd-4f58-8888-687c8a78c640"
			}
			var machines vipScopeMachineRepo
			var instances fakeArchitectureInstanceRepo
			db := map[int]*sql.DB{}
			for i := first; i < first+3; i++ {
				id := name(i)
				machines.items = append(machines.items, machine.Machine{ID: id, IP: id, Cluster: "drill"})
				instances.items = append(instances.items, mysqlapp.Instance{MachineID: id, Port: 3306})
				n := ha.ArchitectureNodeRequest{MachineID: id, Port: 3306, Role: "M", ElectionPriority: 100 - i}
				if i != first {
					n.Role = "S"
					if first == 4 {
						n.SourceMachineID = "n4"
					}
				}
				intent.Nodes = append(intent.Nodes, n)
				d, e := sql.Open("mysql", "mha:"+pass+"@tcp("+id+":3306)/?timeout=1s&readTimeout=60s")
				if e != nil {
					t.Fatal(e)
				}
				defer d.Close()
				db[i] = d
			}
			r := &drillStore{intent: intent}
			svc := NewHAService(r, machines, instances, r)
			svc.tasks = &TaskService{}
			a := newAlertMemoryRepo()
			svc.alerts = NewAlertService(a)
			if e := svc.alerts.EnsureDefaults(ctx); e != nil {
				t.Fatal(e)
			}
			var observedErr error
			observe := func() int {
				var e error
				if first == 1 {
					e = svc.reconcileMGRIntent(ctx, r.intent)
				} else {
					e = svc.reconcileAsyncIntent(ctx, r.intent)
				}
				observedErr = e
				count := 0
				for _, ev := range a.events {
					if ev.Status == "firing" {
						count++
						t.Log("firing", ev.Metric)
					}
				}
				t.Log("observation", e, "active", count)
				return count
			}
			exec := func(i int, q string) {
				t.Helper()
				if _, e := db[i].Exec(q); e != nil {
					t.Fatal(i, e)
				}
			}
			get := func(i int, q string) string {
				var v string
				if db[i].QueryRow(q).Scan(&v) != nil {
					return ""
				}
				return v
			}
			wait := func(label string, f func() bool) {
				t.Helper()
				until := time.Now().Add(45 * time.Second)
				for !f() {
					if time.Now().After(until) {
						t.Fatal("timeout", label)
					}
					time.Sleep(250 * time.Millisecond)
				}
			}
			check := func(from, rows int) {
				wait("GTID and rows", func() bool {
					g := get(from, "SELECT @@global.gtid_executed")
					if g == "" {
						return false
					}
					for i := range db {
						if get(i, "SELECT @@global.gtid_executed") != g || get(i, "SELECT CONCAT(COUNT(*),':',SUM(v<>SHA2(id,256)),':',MIN(id),':',MAX(id)) FROM drill.probe") != fmt.Sprintf("%d:0:1:%d", rows, rows) {
							return false
						}
					}
					return true
				})
				t.Log("consistent GTIDs and checksums", rows)
			}
			exec(first, "CREATE DATABASE drill")
			exec(first, "CREATE TABLE drill.probe(id INT PRIMARY KEY,v CHAR(64))")
			exec(first, "INSERT INTO drill.probe WITH RECURSIVE seq AS (SELECT 1 x UNION ALL SELECT x+1 FROM seq WHERE x<100) SELECT x,SHA2(x,256) FROM seq")
			check(first, 100)
			if first == 4 {
				exec(4, "SET PERSIST_ONLY super_read_only=ON")
				exec(4, "SET PERSIST_ONLY offline_mode=ON")
			}
			if observe() != 0 || observedErr != nil {
				t.Error("baseline alarms")
			}
			rows := 101
			if first == 4 {
				exec(6, "STOP REPLICA SQL_THREAD")
				exec(4, "INSERT INTO drill.probe VALUES(101,SHA2(101,256))")
				rows = 102
			}
			start := time.Now()
			fmt.Printf("KILL%d\n", first)
			wait("crash", func() bool { return db[first].Ping() != nil })
			if observe() == 0 {
				t.Error("missing outage alarm")
			}
			writer := 0
			find := func() bool {
				writer = 0
				for i := range db {
					if get(i, "SELECT @@global.read_only+@@global.super_read_only") == "0" {
						if writer != 0 {
							t.Fatal("multiple writers")
						}
						writer = i
					}
				}
				return writer != 0
			}
			if first == 1 {
				wait("MGR election", find)
				t.Log("MGR elected", writer, time.Since(start))
				observe()
				exec(writer, "INSERT INTO drill.probe VALUES(101,SHA2(101,256))")
			} else if find() {
				t.Fatal("promotion before fencing")
			}
			fmt.Printf("START%d\n", first)
			wait("restart", func() bool { return db[first].Ping() == nil })
			if first == 1 {

				wait("MGR rejoin", func() bool {
					return get(1, "SELECT COUNT(*) FROM performance_schema.replication_group_members WHERE member_state='ONLINE'") == "3"
				})
			} else {
				wait("replica reconnect", func() bool {
					return get(5, "SELECT SERVICE_STATE FROM performance_schema.replication_connection_status") == "ON"
				})
				if observe() == 0 || find() {
					t.Fatal("promoted with incomplete replay")
				}
				exec(6, "START REPLICA SQL_THREAD")
				check(4, 101)
				observe()
				if !find() || writer == 4 {
					t.Fatal("no safe promotion after fenced restart")
				}
				t.Log("async elected", writer, time.Since(start))
				exec(writer, "INSERT INTO drill.probe VALUES(102,SHA2(102,256))")
			}
			check(writer, rows)
			if !find() || writer == first || observe() != 0 || observedErr != nil {
				t.Fatal("failback or active alert")
			}
		})
	}
}
