#!/bin/sh
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

VERSION=${1:-$(go run ./cmd/gmha version)}
EMBED_VERSION=$(printf '%s' "$VERSION" | sed 's/^v/V/')
VERSION_NUMBER=$(printf '%s' "$EMBED_VERSION" | sed 's/^V//')
OUTPUT_BASE="gmha-${EMBED_VERSION}-macos-universal"
PKG="$ROOT/dist/$OUTPUT_BASE.pkg"
ZIP="$ROOT/dist/$OUTPUT_BASE.zip"
BUILD_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/gmha-macos-build.XXXXXX")
trap 'rm -rf "$BUILD_ROOT"' EXIT INT TERM

APP="$BUILD_ROOT/payload/Applications/GMHA.app"
CONTENTS="$APP/Contents"
RUNTIME="$CONTENTS/Resources/runtime"

checksum_file() {
  shasum -a 256 "$1" | awk '{print $1}'
}

for tool in npm go lipo pkgbuild codesign ditto plutil; do
  command -v "$tool" >/dev/null 2>&1 || {
    echo "missing required macOS build tool: $tool" >&2
    exit 1
  }
done

cd "$ROOT/internal/interface/http/frontend"
npm run build

cd "$ROOT"
mkdir -p "$CONTENTS/MacOS" "$RUNTIME/bin" "$RUNTIME/software/gmha-agent" "$RUNTIME/docs"

for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath \
    -ldflags="-s -w -X gmha/internal/buildinfo.Version=$EMBED_VERSION" \
    -o "$BUILD_ROOT/gmha-$arch" ./cmd/gmha
  CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath \
    -ldflags="-s -w" -o "$BUILD_ROOT/gmha-web-$arch" ./cmd/gmha-web
done

lipo -create "$BUILD_ROOT/gmha-amd64" "$BUILD_ROOT/gmha-arm64" -output "$RUNTIME/gmha"
lipo -create "$BUILD_ROOT/gmha-web-amd64" "$BUILD_ROOT/gmha-web-arm64" -output "$RUNTIME/gmha-web"

for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags="-s -w -X gmha/internal/buildinfo.Version=$EMBED_VERSION" \
    -o "$RUNTIME/bin/agentd-linux-$arch" ./cmd/agent
done

cp "$ROOT/packaging/macos/GMHA" "$CONTENTS/MacOS/GMHA"
sed "s/__VERSION__/$VERSION_NUMBER/g" "$ROOT/packaging/macos/Info.plist" > "$CONTENTS/Info.plist"
cp "$ROOT/packaging/README-macos.md" "$RUNTIME/README.md"
cp "$ROOT/docs/linux-compatibility.md" "$RUNTIME/docs/linux-compatibility.md"
cp "$RUNTIME/bin/agentd-linux-amd64" "$RUNTIME/software/gmha-agent/gmha-agent-${EMBED_VERSION}-linux-amd64.bin"
cp "$RUNTIME/bin/agentd-linux-arm64" "$RUNTIME/software/gmha-agent/gmha-agent-${EMBED_VERSION}-linux-arm64.bin"

AMD64_SHA=$(checksum_file "$RUNTIME/bin/agentd-linux-amd64")
ARM64_SHA=$(checksum_file "$RUNTIME/bin/agentd-linux-arm64")
cat > "$RUNTIME/software/.gmha-package-index.json" <<EOF
{
  "items": {
    "gmha-agent/gmha-agent-${EMBED_VERSION}-linux-amd64.bin": {
      "arch": "x86_64",
      "version": "$EMBED_VERSION",
      "sha256": "$AMD64_SHA",
      "description": "GMHA $EMBED_VERSION macOS 发行包内置的 Linux x86_64 Agent"
    },
    "gmha-agent/gmha-agent-${EMBED_VERSION}-linux-arm64.bin": {
      "arch": "aarch64",
      "version": "$EMBED_VERSION",
      "sha256": "$ARM64_SHA",
      "description": "GMHA $EMBED_VERSION macOS 发行包内置的 Linux ARM64 Agent"
    }
  }
}
EOF

chmod 0755 "$CONTENTS/MacOS/GMHA" "$RUNTIME/gmha" "$RUNTIME/gmha-web" \
  "$RUNTIME/bin/agentd-linux-amd64" "$RUNTIME/bin/agentd-linux-arm64" \
  "$RUNTIME/software/gmha-agent/gmha-agent-${EMBED_VERSION}-linux-amd64.bin" \
  "$RUNTIME/software/gmha-agent/gmha-agent-${EMBED_VERSION}-linux-arm64.bin"

plutil -lint "$CONTENTS/Info.plist"
codesign --force --deep --sign - "$APP"
codesign --verify --deep --strict "$APP"

mkdir -p "$ROOT/dist"
rm -f "$PKG" "$PKG.sha256" "$ZIP" "$ZIP.sha256"
pkgbuild --root "$BUILD_ROOT/payload" \
  --identifier club.weiyaonas.gmha.pkg \
  --version "$VERSION_NUMBER" \
  --install-location / \
  "$PKG"
ditto -c -k --sequesterRsrc --keepParent "$APP" "$ZIP"

(cd "$ROOT/dist" && shasum -a 256 "$(basename "$PKG")" > "$(basename "$PKG").sha256")
(cd "$ROOT/dist" && shasum -a 256 "$(basename "$ZIP")" > "$(basename "$ZIP").sha256")

echo "$PKG"
echo "$PKG.sha256"
echo "$ZIP"
echo "$ZIP.sha256"
