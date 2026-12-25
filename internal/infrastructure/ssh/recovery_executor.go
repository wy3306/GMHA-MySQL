package ssh

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	machinedomain "gmha/internal/domain/machine"
)

// RecoveryExecutor 通过 SSH 执行 Agent 恢复操作（检查状态、启动、重启）。
type RecoveryExecutor struct {
	client *Client
}

func NewRecoveryExecutor(client *Client) *RecoveryExecutor {
	return &RecoveryExecutor{client: client}
}

func (e *RecoveryExecutor) Inspect(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error) {
	out, err := e.client.RunOutput(ctx, endpoint, auth, agentRecoveryDiagnostics)
	return strings.TrimSpace(string(out)), err
}

func (e *RecoveryExecutor) Start(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error) {
	out, err := e.client.RunOutput(ctx, endpoint, auth, recoveryActivationCommand("start"))
	return strings.TrimSpace(string(out)), err
}

func (e *RecoveryExecutor) Restart(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth) (string, error) {
	out, err := e.client.RunOutput(ctx, endpoint, auth, recoveryActivationCommand("restart"))
	return strings.TrimSpace(string(out)), err
}

// Keep the activation exit status: diagnostics must never turn failure into success.
func recoveryActivationCommand(action string) string {
	return `rc=0
systemctl daemon-reload && systemctl reset-failed gmha-agent.service && systemctl enable gmha-agent.service && systemctl ` + action + ` gmha-agent.service && systemctl is-active --quiet gmha-agent.service || rc=$?
` + agentRecoveryDiagnostics + `
exit "$rc"`
}

const agentRecoveryDiagnostics = `systemctl is-active gmha-agent.service || true
systemctl is-enabled gmha-agent.service || true
systemctl status gmha-agent.service --no-pager --full -n 20 || true
journalctl -u gmha-agent.service -n 30 --no-pager || true
dir=$(systemctl show gmha-agent.service -p WorkingDirectory --value 2>/dev/null || true)
if [ -n "$dir" ] && [ -f "$dir/logs/agent.log" ]; then tail -c 8192 "$dir/logs/agent.log"; fi
true`

// RepairManagerAddresses verifies both return paths before modifying the file.
func (e *RecoveryExecutor) RepairManagerAddresses(ctx context.Context, endpoint machinedomain.Endpoint, auth machinedomain.SSHAuth, id, dir, address, httpPort string) error {
	script, err := repairManagerScript(id, dir, address, httpPort)
	if err != nil {
		return err
	}
	if _, err = e.client.RunOutput(ctx, endpoint, auth, script); err != nil {
		return fmt.Errorf("Agent %s 回连 %s 和任务端口 %s 校验或配置更新失败: %w", endpoint.IP, address, httpPort, err)
	}
	return nil
}
func repairManagerScript(id, dir, address, httpPort string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host).To4() == nil || !filepath.IsAbs(dir) || id == "" {
		return "", fmt.Errorf("invalid Agent callback destination or identity")
	}
	for _, p := range []string{port, httpPort} {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid callback port")
		}
	}
	script := "config=" + shellQuote(filepath.Join(dir, "agent.yaml")) + "\nexpected=" + shellQuote(id) + "\nhost=" + shellQuote(host) + "\nport=" + shellQuote(port) + "\nhttp_port=" + shellQuote(httpPort) + "\n" + `set -eu
test -f "$config" && test ! -L "$config" || exit 41
test "$(awk '$1=="machine_id:" {print $2}' "$config")" = "$expected" || exit 42
old=$(awk '$1=="manager_grpc_addr:" {print $2}' "$config")
web=$(awk '$1=="manager_http_addr:" {print $2}' "$config")
test -n "$old" || exit 43
# Never replace a DNS, TLS or multi-address policy during SSH recovery.
printf '%s\n' "$old" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]+$' || exit 0
if [ -n "$web" ]; then
 printf '%s\n' "$web" | grep -Eq '^http://([0-9]{1,3}\.){3}[0-9]{1,3}:[0-9]+/?$' || exit 0
fi
timeout 4 bash -c 'exec 3<>/dev/tcp/$1/$2' probe "$host" "$port" || exit 44
timeout 4 bash -c 'exec 3<>/dev/tcp/$1/$2' probe "$host" "$http_port" || exit 45
# Preserve explicit TLS and DNS endpoints. Replace only local IP addresses.
case "$web" in
 ""|http://[0-9]*:* ) newweb="http://$host:$http_port";;
 *) newweb="$web";;
esac
tmp=$(mktemp "$config.tmp.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cp -p "$config" "$tmp"
awk -v grpc="$host:$port" -v http="$newweb" '
 $1=="manager_grpc_addr:" {print "manager_grpc_addr: " grpc;next}
 $1=="manager_http_addr:" {print "manager_http_addr: " http;seen=1;next}
 {print}
 END {if(!seen) print "manager_http_addr: " http}
' "$config" > "$tmp"
grep -Fxq "manager_grpc_addr: $host:$port" "$tmp"
grep -Fxq "manager_http_addr: $newweb" "$tmp"
cmp -s "$config" "$tmp" && exit 0
cp -p "$config" "$tmp.previous"
mv -f "$tmp.previous" "$config.before-grpc"
mv -f "$tmp" "$config"`
	return script, nil
}
