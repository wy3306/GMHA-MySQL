package app

import (
	"context"
	"encoding/json"
	d "gmha/internal/domain/sqldiagnostic"
	task "gmha/internal/domain/task"
	"gmha/internal/mysql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentVersionChangeGuard(t *testing.T) {
	for _, tc := range []struct {
		from, to, cf, ct string
		n                int
		allowed          bool
	}{
		{"V0.3.3", "V0.3.4", "", "", 3, true}, {"V0.3.3", "V0.3.3", "", "", 1, false}, {"unknown", "V0.3.3", "", "", 1, false},
		{"V0.3.4", "V0.3.3", "", "", 1, false}, {"V0.3.4", "V0.3.3", "V0.3.4", "V0.3.3", 1, true},
		{"V0.3.4", "V0.3.3", "V0.3.4", "V0.3.3", 2, false}, {"V0.3.5", "V0.3.3", "V0.3.4", "V0.3.3", 1, false},
	} {
		if (validateAgentChange(tc.from, tc.to, tc.cf, tc.ct, tc.n) == nil) != tc.allowed {
			t.Errorf("wrong decision: %+v", tc)
		}
	}
}
func TestAgentDefaultIsDurableAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	p := &PackageService{storagePath: dir}
	u := &UpgradeService{packages: p}
	a := &AgentService{packages: p}
	if e := savePackageIndex(dir, packageIndex{AgentDefaults: map[string]AgentInstallDefault{"x86_64": {Name: "missing.bin", Version: "V0.3.3"}}}); e != nil {
		t.Fatal(e)
	}
	if _, _, err := a.installBinary("linux", "amd64"); err == nil || !strings.Contains(err.Error(), "missing.bin") {
		t.Fatalf("missing pin: %v", err)
	}
	if e := u.SetAgentDefault("amd64", ""); e != nil {
		t.Fatal(e)
	}
	if v, e := p.agentDefaults(); e != nil || len(v) != 0 {
		t.Fatal(v, e)
	}
	if ValidateAgentUpload("aarch64", "V0.3.4", "fake.bin", []byte("bad")) == nil {
		t.Fatal("bad upload")
	}
}
func TestLocalAgentArtifact(t *testing.T) {
	path := os.Getenv("GMHA_TEST_AGENT_ELF")
	if path == "" {
		t.Skip("optional linux agent artifact")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = ValidateAgentUpload("x86_64", "V0.3.4", "agent.bin", b); e != nil {
		t.Fatal(e)
	}
	if ValidateAgentUpload("aarch64", "V0.3.4", "agent.bin", b) == nil {
		t.Fatal("wrong architecture")
	}
	dir := t.TempDir()
	p := &PackageService{storagePath: dir}
	u := &UpgradeService{packages: p}
	a := &AgentService{packages: p}
	for _, v := range []string{"V0.3.4", "V0.3.5"} {
		if _, e = p.SaveUploadWithMetadata("gmha-agent", "x86_64", v+".bin", v, "", strings.NewReader(string(b))); e != nil {
			t.Fatal(e)
		}
	}
	if e = u.SetAgentDefault("x86_64", "V0.3.4.bin"); e != nil {
		t.Fatal(e)
	}
	if _, v, e := a.installBinary("linux", "amd64"); e != nil || v != "V0.3.4" {
		t.Fatal(v, e)
	}
	if e = p.Delete("gmha-agent", "V0.3.4.bin"); e == nil {
		t.Fatal("deleted pinned file")
	}
	if e = os.WriteFile(filepath.Join(dir, "gmha-agent", "V0.3.4.bin"), []byte("changed"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, _, e = a.installBinary("linux", "amd64"); e == nil {
		t.Fatal("tampered file")
	}
}

type testDiagnosticPeer struct{ s *TaskService }

func (p *testDiagnosticPeer) Send(env task.DispatchEnvelope) error {
	b, _ := json.Marshal(mysql.DiagnosticSample{Sessions: []d.Session{{ProcessID: 23}}})
	reply := task.ReportEnvelope{Kind: mysql.DiagnosticProbe, TaskID: env.Task.ID, Result: b}
	p.s.AcceptDiagnostic(&testDiagnosticPeer{}, task.ReportEnvelope{Kind: mysql.DiagnosticProbe, TaskID: env.Task.ID, Error: "wrong connection"})
	p.s.AcceptDiagnostic(p, reply)
	return nil
}
func TestDiagnosticAgentReplyBoundToConnection(t *testing.T) {
	s := NewTaskService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	q := mysql.DiagnosticRequest{Instance: d.Instance{MachineID: "m", Port: 3306}}
	p := &testDiagnosticPeer{s}
	s.RegisterAgentForMachineWithCapabilities("a", "m", p, nil)
	if _, e := s.diagnostic(context.Background(), q); e == nil {
		t.Fatal("old agent accepted")
	}
	s.RegisterAgentForMachineWithCapabilities("a", "m", p, []string{mysql.DiagnosticProbe})
	v, e := s.diagnostic(context.Background(), q)
	if e != nil || len(v.Sessions) != 1 || v.Sessions[0].Instance != q.Instance || len(s.diagnostics) != 0 {
		t.Fatal(v, e)
	}
}

type diagnosticWriteTest struct {
	SQLDiagnosticRepository
	saved bool
}

func (r *diagnosticWriteTest) SaveSessionSnapshot(_ context.Context, _ d.Instance, _ time.Time, rows []d.Session) error {
	r.saved = len(rows) == 1 && rows[0].ProcessID == 23
	return nil
}
func (r *diagnosticWriteTest) SaveInstanceStatus(context.Context, d.InstanceStatus) error { return nil }
func TestDiagnosticFallbackWhenDirectConnectionUnavailable(t *testing.T) {
	tasks := NewTaskService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	tasks.RegisterAgentForMachineWithCapabilities("a", "m", &testDiagnosticPeer{tasks}, []string{mysql.DiagnosticProbe})
	repo := &diagnosticWriteTest{}
	svc := SQLDiagnosticService{tasks: tasks, repo: repo, config: d.DefaultConfig()}
	_, st, e := svc.collectInstance(context.Background(), d.Instance{MachineID: "m", MachineIP: "127.0.0.1", Port: 65536}, mysql.DiagnosticCredential{Username: "monitor", Password: "fixture"}, true)
	if e != nil || !repo.saved || st.Source != "agent" || st.Status != "ok" {
		t.Fatal(st, e)
	}
}
