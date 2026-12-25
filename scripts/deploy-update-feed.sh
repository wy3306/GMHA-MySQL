#!/usr/bin/env bash
# The private signing key never leaves the build host.
set -euo pipefail
cd "$(dirname "$0")/.."
host=${GMHA_RELEASE_HOST:-root@47.106.187.138}
version=${1:?usage: deploy-update-feed.sh Vx.y.z}
[[ $version =~ ^V[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
out=dist/updates/$version
test -s "$out/feed/catalog.json"
remote=(ssh -o BatchMode=yes -o ConnectTimeout=8 "$host")
platform=$("${remote[@]}" 'test "$(id -u)" = 0 && command -v systemctl >/dev/null && command -v curl >/dev/null && uname -sm')
case "$platform" in
  "Linux x86_64") arch=amd64 ;;
  "Linux aarch64") arch=arm64 ;;
  *) echo "Unsupported platform $platform" >&2; exit 1 ;;
esac
stage=$("${remote[@]}" 'umask 077; mktemp -d /tmp/gmha-release.XXXXXXXX')
[[ $stage =~ ^/tmp/gmha-release\.[A-Za-z0-9]+$ ]] || exit 1
trap '"${remote[@]}" "rm -rf -- $stage"' EXIT
(cd "$out" && COPYFILE_DISABLE=1 tar -cf - "gmha-release-$arch" feed/catalog.json feed/*.bin) | "${remote[@]}" "tar -xf - -C $stage"
"${remote[@]}" "bash -se -- $stage $arch" <<'REMOTE'
set -euo pipefail
cd "$1"
root=/opt/gmha-release
unit=/etc/systemd/system/gmha-release.service
install -d -m 755 "$root/feed"
exec 9>"$root/deploy.lock"
flock -n 9
if [[ -e $unit ]] && ! grep -q '^# GMHA managed release service$' "$unit"; then
  echo "Unmanaged service exists" >&2; exit 1
fi
if [[ ! -e $unit ]] && ss -H -lnt 'sport = :9188' | grep -q .; then
  echo "Port 9188 is in use" >&2; exit 1
fi
for file in feed/*.bin; do
  if [[ -e "$root/$file" ]]; then
    cmp "$file" "$root/$file"
  else
    install -m 644 "$file" "$root/$file.new"
    mv "$root/$file.new" "$root/$file"
  fi
done
if [[ -e "$root/feed/catalog.json" ]]; then cp "$root/feed/catalog.json" "$1/previous"; fi
if [[ -e "$root/server" ]]; then cp "$root/server" "$1/previous-server"; fi
if [[ -e "$unit" ]]; then cp "$unit" "$1/previous-unit"; fi
rollback() {
  trap - ERR
  if [[ -e previous && -e previous-server && -e previous-unit ]]; then
    install -m 644 previous "$root/feed/catalog.json"
    install -m 755 previous-server "$root/server.restore"
    mv "$root/server.restore" "$root/server"
    install -m 644 previous-unit "$unit"
    systemctl daemon-reload
    systemctl restart gmha-release
  else
    systemctl disable --now gmha-release || true
  fi
  exit 1
}
trap rollback ERR
cat > service <<'UNIT'
# GMHA managed release service
[Unit]
Description=GMHA signed release feed
After=network.target
[Service]
User=nobody
ExecStart=/opt/gmha-release/server -dir /opt/gmha-release/feed -listen :9188
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
[Install]
WantedBy=multi-user.target
UNIT
install -m 644 feed/catalog.json "$root/feed/catalog.json.new"
mv "$root/feed/catalog.json.new" "$root/feed/catalog.json"
if ! cmp -s "gmha-release-$2" "$root/server" || ! cmp -s service "$unit"; then
  install -m 755 "gmha-release-$2" "$root/server.new"
  mv "$root/server.new" "$root/server"
  install -m 644 service "$unit"
  systemctl daemon-reload
  systemctl restart gmha-release
fi
systemctl enable --now gmha-release
for i in {1..10}; do
  if curl -fsS --max-time 3 http://127.0.0.1:9188/v1/latest | cmp -s - feed/catalog.json; then
    echo "Release service healthy"; exit 0
  fi
  sleep 1
done
false
REMOTE
