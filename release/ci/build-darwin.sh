#!/usr/bin/env bash
# release/ci/build-darwin.sh — собрать архивы s3proxy для macOS (amd64 + arm64).
# env: VERSION, REV (default 1), TAP_VER, ARCHS (default "amd64 arm64"), OUT.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
need_cmd go
need_cmd tar
need_cmd sha256sum

VERSION="${VERSION:-$(project_version)}"
validate_version "$VERSION"
REV="${REV:-1}"
TAP_VER="${TAP_VER:-$(tap_ver "$VERSION" "$REV")}"
ARCHS="${ARCHS:-amd64 arm64}"
OUT="${OUT:-$REL_ROOT/dist}"
mkdir -p "$OUT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for arch in $ARCHS; do
  stage="$WORK/stage-$arch"
  mkdir -p "$stage"
  (cd "$PROJECT_SRC" && \
    CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" \
      go build -trimpath -buildvcs=false \
        -ldflags "-s -w -buildid=" \
        -o "$stage/s3proxy" ./cmd/s3proxy)
  install -m 0644 "$PROJECT_SRC/README.md" "$stage/README.md"
  install -m 0644 "$PROJECT_SRC/LICENSE" "$stage/LICENSE"

  name="s3proxy-$TAP_VER-darwin-$arch.tar.gz"
  tar -czf "$OUT/$name" -C "$stage" s3proxy README.md LICENSE
  (cd "$OUT" && sha256sum "$name" > "$name.sha256")
  echo "built: $OUT/$name"
done
