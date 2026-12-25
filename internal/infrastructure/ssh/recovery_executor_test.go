package ssh

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryPreservesActivationFailure(t *testing.T) {
	for _, action := range []string{"start", "restart"} {
		for _, fail := range []string{"daemon-reload", "reset-failed", "enable", action, "is-active", "none"} {
			t.Run(action+"/"+fail, func(t *testing.T) {
				dir := t.TempDir()
				script := "#!/bin/sh\necho \"$*\" >> \"$CALLS\"\nif [ \"$1\" = \"$FAIL\" ]; then exit 23; fi\n"
				if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte("#!/bin/sh\necho startup-diagnostic\n"), 0700); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("sh", "-c", recoveryActivationCommand(action))
				cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAIL="+fail, "CALLS="+filepath.Join(dir, "calls"))
				out, err := cmd.CombinedOutput()
				if fail == "none" && err != nil {
					t.Fatal(err)
				}
				if fail != "none" && (err == nil || cmd.ProcessState.ExitCode() != 23) {
					t.Fatalf("failure swallowed: %v %s", err, out)
				}
				if !strings.Contains(string(out), "startup-diagnostic") {
					t.Fatalf("missing diagnostics: %s", out)
				}
				calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
				if fail == "none" && !strings.Contains(string(calls), "enable gmha-agent.service") {
					t.Fatal("boot activation missing")
				}
			})
		}
	}
}

func TestRecoveryUpdatesBothManagerAddresses(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "agent.yaml")
	original := "machine_id: machine-demo\nmanager_grpc_addr: 192.0.2.1:9100\nmanager_http_addr: http://192.0.2.1:8080\nheartbeat_interval: 5s\n"
	if err := os.WriteFile(config, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	script, err := repairManagerScript("machine-demo", dir, "192.0.2.9:9101", "8081")
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []string{"timeout(){ test \"$7\" != 8081; }", "timeout(){ return 0; }"} {
		cmd := exec.Command("bash", "-c", probe+"\n"+script)
		output, err := cmd.CombinedOutput()
		data, _ := os.ReadFile(config)
		if strings.Contains(probe, "test") {
			if err == nil || string(data) != original {
				t.Fatalf("failed HTTP probe changed configuration %v", err)
			}
			continue
		}
		if err != nil || !strings.Contains(string(data), "http://192.0.2.9:8081") || !strings.Contains(string(data), "192.0.2.9:9101") || !strings.Contains(string(data), "heartbeat_interval: 5s") {
			t.Fatalf("repair: %v %s %s", err, output, data)
		}
	}
}
