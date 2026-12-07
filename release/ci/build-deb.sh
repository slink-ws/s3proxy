#!/usr/bin/env bash
# release/ci/build-deb.sh — собрать .deb для s3proxy (amd64 + arm64).
# env: VERSION, REV (default 1), ARCHS (default "amd64 arm64"), OUT.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
need_cmd go
need_cmd dpkg-deb

VERSION="${VERSION:-$(project_version)}"
validate_version "$VERSION"
REV="${REV:-1}"
ARCHS="${ARCHS:-amd64 arm64}"
OUT="${OUT:-$REL_ROOT/dist}"
mkdir -p "$OUT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

build_bin() {
  local arch="$1"
  (cd "$PROJECT_SRC" && \
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
      go build -trimpath -buildvcs=false \
        -ldflags "-s -w -buildid=" \
        -o "$WORK/s3proxy-$arch" ./cmd/s3proxy)
}

for arch in $ARCHS; do
  build_bin "$arch"
  stage="$WORK/stage-$arch"
  install -d "$stage/DEBIAN" \
    "$stage/usr/bin" \
    "$stage/usr/share/doc/s3proxy"

  install -m 0755 "$WORK/s3proxy-$arch" "$stage/usr/bin/s3proxy"
  install -m 0644 "$PROJECT_SRC/LICENSE" "$stage/usr/share/doc/s3proxy/copyright"
  install -m 0644 "$PROJECT_SRC/README.md" "$stage/usr/share/doc/s3proxy/README.md"

  {
    echo "s3proxy ($VERSION-$REV) stable; urgency=medium"
    echo
    echo "  * Release $VERSION."
    echo
    echo " -- slink <repo@slink.ws>  $(date -R)"
  } > "$stage/usr/share/doc/s3proxy/changelog.Debian"
  gzip -9n "$stage/usr/share/doc/s3proxy/changelog.Debian"

  size="$(du -sk "$stage" | awk '{print $1}')"
  cat > "$stage/DEBIAN/control" <<EOF
Package: s3proxy
Version: $VERSION-$REV
Architecture: $arch
Maintainer: slink <repo@slink.ws>
Installed-Size: $size
Section: utils
Priority: optional
Homepage: https://github.com/slink-ws/s3proxy
Description: Authenticating S3 gateway for Mattermost media
 s3proxy verifies SigV4 and aws-chunked signatures from Mattermost and
 streams requests to a backend S3 with the provider key, without buffering.
EOF

  dpkg-deb --root-owner-group --build "$stage" \
    "$OUT/s3proxy_${VERSION}-${REV}_${arch}.deb"
  echo "built: $OUT/s3proxy_${VERSION}-${REV}_${arch}.deb"
done
