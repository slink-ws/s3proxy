#!/usr/bin/env bash
# release/ci/site.sh — render and publish the project's static site.
#
# Versions are read from the public indexes, not from pipeline inputs:
#   stable   ↔ https://apt.slink.ws/<p>/dists/stable/main/binary-amd64/Packages
#   unstable ↔ https://apt.slink.ws/<p>/dists/unstable/main/binary-amd64/Packages
#   tap      ↔ https://tap.slink.ws/<p>/index.json (latest s3proxy-*-darwin-arm64)
# An unreachable index yields an empty value (the page shows "—").
#
# env: PROJECT, CHANNEL, VERSION, TAP_VER, REPO_PUB_URL,
#      REPO_PUB_TOKEN_PUBLISH, DRY_RUN, SITE_DIR.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

project="${PROJECT:-s3proxy}"
tap_fallback="${TAP_VER:-}"
site_dir="${SITE_DIR:-$PROJECT_SRC/site}"
repo_pub_url="${REPO_PUB_URL:-https://repo.slink.ws}"
dry_run="${DRY_RUN:-0}"

apt_stable_url="${SITE_APT_STABLE_URL:-https://apt.slink.ws/$project/dists/stable/main/binary-amd64/Packages}"
apt_unstable_url="${SITE_APT_UNSTABLE_URL:-https://apt.slink.ws/$project/dists/unstable/main/binary-amd64/Packages}"
tap_index_url="${SITE_TAP_INDEX_URL:-https://tap.slink.ws/$project/index.json}"

# fetch_first_version prints the first "Version: X" value, or nothing when the
# index is unreachable.
fetch_first_version() {
  curl -fsS --max-time 15 "$1" 2>/dev/null | awk '/^Version: /{print $2; exit}' || true
}

# fetch_tap_file prints the source name of the newest darwin-arm64 tarball.
fetch_tap_file() {
  local url="$1" tmp
  tmp="$(mktemp "${TMPDIR:-/tmp}/site-tap.XXXXXX")"
  if ! curl -fsS --max-time 15 "$url" -o "$tmp" 2>/dev/null; then
    rm -f "$tmp"
    return 0
  fi
  if command -v jq >/dev/null 2>&1; then
    jq -r '[.entries[]? | select(.name | test("^s3proxy-.*-darwin-arm64\\.tar\\.gz$"))]
           | sort_by(.modified) | (last // empty) | .name // empty' "$tmp" || true
  elif command -v python3 >/dev/null 2>&1; then
    python3 - "$tmp" <<'PY'
import json
import sys

try:
    with open(sys.argv[1]) as fh:
        doc = json.load(fh)
except Exception:
    sys.exit(0)

items = [
    e for e in doc.get("entries", [])
    if isinstance(e.get("name"), str)
    and e["name"].startswith("s3proxy-")
    and e["name"].endswith("-darwin-arm64.tar.gz")
]
items.sort(key=lambda e: e.get("modified", ""))
if items:
    sys.stdout.write(items[-1]["name"])
PY
  fi
  rm -f "$tmp"
}

# sed_escape escapes a replacement for use with a "|" sed delimiter.
sed_escape() {
  printf '%s' "$1" | sed 's/[|&]/\\&/g'
}

stable_version="$(fetch_first_version "$apt_stable_url")"
unstable_version="$(fetch_first_version "$apt_unstable_url")"

tap_version="$tap_fallback"
tap_file="$(fetch_tap_file "$tap_index_url")"
if [ -n "$tap_file" ]; then
  tap_version="${tap_file#s3proxy-}"
  tap_version="${tap_version%-darwin-arm64.tar.gz}"
fi

updated_at="$(date -u '+%Y-%m-%d %H:%M UTC')"

echo "site: stable=$stable_version unstable=$unstable_version tap=$tap_version"

render() {
  local src="$1" dst="$2"
  sed \
    -e "s|{{STABLE_VERSION}}|$(sed_escape "$stable_version")|g" \
    -e "s|{{UNSTABLE_VERSION}}|$(sed_escape "$unstable_version")|g" \
    -e "s|{{TAP_VER}}|$(sed_escape "$tap_version")|g" \
    -e "s|{{UPDATED_AT}}|$(sed_escape "$updated_at")|g" \
    "$src" > "$dst"
}

[ -d "$site_dir" ] || { echo "site: нет каталога $site_dir" >&2; exit 1; }

out_dir="$(mktemp -d "${TMPDIR:-/tmp}/site-out.XXXXXX")"
trap 'rm -rf "$out_dir"' EXIT

uploaded=0
# Assets first, index.html last, so a live site never points at stale assets.
for name in style.css app.js index.html; do
  src="$site_dir/$name"
  [ -f "$src" ] || { echo "site: пропуск отсутствующего $name" >&2; continue; }
  dst="$out_dir/$name"
  render "$src" "$dst"

  case "$name" in
    *.html) ctype="text/html; charset=utf-8" ;;
    *.css) ctype="text/css; charset=utf-8" ;;
    *.js) ctype="application/javascript; charset=utf-8" ;;
    *) ctype="application/octet-stream" ;;
  esac

  url="$repo_pub_url/v1/site?project=$project&path=$name"
  if [ "$dry_run" = 1 ]; then
    echo "DRY_RUN: PUT $url ($name, $ctype)"
    continue
  fi
  [ -n "${REPO_PUB_TOKEN_PUBLISH:-}" ] || { echo "site: нет REPO_PUB_TOKEN_PUBLISH" >&2; exit 1; }
  curl -sS --fail-with-body -X PUT \
    -H "Authorization: Bearer $REPO_PUB_TOKEN_PUBLISH" \
    -H "Content-Type: $ctype" \
    --data-binary "@$dst" "$url" >/dev/null
  echo "uploaded: $project/$name"
  uploaded=$((uploaded + 1))
done

if [ "$dry_run" = 1 ]; then
  echo "DRY_RUN: сайт не загружен"
  exit 0
fi
[ "$uploaded" -gt 0 ] || { echo "site: в $site_dir нет файлов для загрузки" >&2; exit 1; }
