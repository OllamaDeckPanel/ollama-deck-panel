#!/usr/bin/env bash
# Build OllamaDeck release: frontend + static Go binaries for linux/amd64 and linux/arm64.
# Needs Go 1.26+ and Node 18+. Output: dist/ollamadeck-<version>-linux.tar.gz
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=${VERSION:-$(grep -oP 'var Version = "\K[^"]+' main.go)}
VERSION=${VERSION#v}
echo "==> 前端"
(cd web && npm ci --no-audit --no-fund && npm run build)
OUT=dist/ollamadeck-$VERSION
rm -rf "$OUT" && mkdir -p "$OUT"
for arch in amd64 arm64; do
  echo "==> linux/$arch"
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.Version=$VERSION" -o "$OUT/ollamadeck-linux-$arch" .
done
cp scripts/install.sh README.md LICENSE "$OUT/"
chmod +x "$OUT/install.sh"
(cd "$OUT" && sha256sum ollamadeck-linux-* > SHA256SUMS)
tar -C dist -czf "dist/ollamadeck-$VERSION-linux.tar.gz" "ollamadeck-$VERSION"
echo "==> dist/ollamadeck-$VERSION-linux.tar.gz"
