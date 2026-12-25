#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:-$(go run ./cmd/gmha version)}
[[ $version =~ ^V[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
out=dist/updates/$version
key=${GMHA_RELEASE_KEY:-.release-private/sign.key}
test -f "$key" || { echo "Missing offline signing key: $key" >&2; exit 1; }
test ! -e "$out/feed/catalog.json" || { echo "Release already built: $out" >&2; exit 1; }
mkdir -p "$out/feed"
(cd internal/interface/http/frontend && npm run build)
names=()
for platform in linux-amd64 linux-arm64 darwin-arm64 darwin-amd64; do
  for component in agent manager; do
    if [[ $component == agent && $platform != linux-* ]]; then continue; fi
    source=gmha
    if [[ $component == agent ]]; then source=agent; fi
    name=gmha-$component-$version-$platform.bin
    echo "Building $name"
    CGO_ENABLED=0 GOOS=${platform%-*} GOARCH=${platform#*-} go build -trimpath -ldflags="-s -w -X gmha/internal/buildinfo.Version=$version" -o "$out/feed/$name" "./cmd/$source"
    names+=("$name")
  done
done
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "$out/gmha-release-$arch" ./cmd/gmha-release
done
go run ./cmd/gmha-release -dir "$out/feed" -sign "$key" "${names[@]}"
echo "Signed $out/feed/catalog.json"
