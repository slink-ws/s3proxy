#!/usr/bin/env bash
# release/tap/update-formula.sh <tap-version> — сгенерировать Formula/s3proxy.rb.
# Имя формулы s3proxy начинается с буквы, поэтому класс — S3proxy
# (Homebrew капитализирует имя формулы), устанавливаемый бинарник — s3proxy.
set -euo pipefail
# shellcheck source=../ci/common.sh
source "$(dirname "${BASH_SOURCE[0]}")/../ci/common.sh"

TAP_VER="${1:?usage: $0 <tap-version>}"
[ -n "${TAP_REPO:-}" ] || { echo "TAP_REPO не задан" >&2; exit 1; }
DIST="$REL_ROOT/tap/dist"

sha_for() {
  local arch="$1"
  local f="$DIST/s3proxy-$TAP_VER-darwin-$arch.tar.gz.sha256"
  [ -f "$f" ] || { echo "нет $f" >&2; exit 1; }
  awk '{print $1}' "$f"
}

SHA_ARM64="$(sha_for arm64)"
SHA_AMD64="$(sha_for amd64)"
mkdir -p "$TAP_REPO/Formula"

cat > "$TAP_REPO/Formula/$TAP_FORMULA_CLI.rb" <<EOF
class S3proxy < Formula
  desc "Authenticating S3 gateway for Mattermost media"
  homepage "https://github.com/slink-ws/s3proxy"
  version "$TAP_VER"
  license "MIT"

  depends_on macos: :monterey

  on_macos do
    on_arm do
      url "$TAP_BASE_URL/s3proxy-$TAP_VER-darwin-arm64.tar.gz"
      sha256 "$SHA_ARM64"
    end

    on_intel do
      url "$TAP_BASE_URL/s3proxy-$TAP_VER-darwin-amd64.tar.gz"
      sha256 "$SHA_AMD64"
    end
  end

  def install
    bin.install "s3proxy"
  end

  test do
    assert_predicate bin/"s3proxy", :executable?
  end
end
EOF
echo "formula: $TAP_REPO/Formula/$TAP_FORMULA_CLI.rb"
