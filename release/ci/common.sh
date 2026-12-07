# release/ci/common.sh — общие функции релизных скриптов s3proxy.
# shellcheck shell=bash
# Подключается из скриптов: source "$(dirname "$0")/common.sh".
set -euo pipefail

CI_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REL_ROOT="$(cd "$CI_DIR/.." && pwd)"

# shellcheck source=../settings.env
source "$REL_ROOT/settings.env"

project_version() {
  local v=""
  if [ -n "${VERSION:-}" ]; then
    v="$VERSION"
  elif [ -f "$PROJECT_SRC/VERSION" ]; then
    v="$(tr -d ' \n' < "$PROJECT_SRC/VERSION")"
  elif command -v git >/dev/null 2>&1 && git -C "$PROJECT_SRC" rev-parse --git-dir >/dev/null 2>&1; then
    v="$(git -C "$PROJECT_SRC" describe --tags --always --dirty 2>/dev/null || true)"
    v="${v#v}"
  fi
  [ -n "$v" ] || { echo "не удалось определить VERSION" >&2; exit 1; }
  printf '%s' "$v"
}

# validate_version принимает X.Y.Z и суффиксы Debian/Alpine: 0.1.1~dev,
# 0.1.0+git1, 0.1.0-rc1. '~' нужен для сортировки unstable ниже stable.
validate_version() {
  local v="$1"
  [[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.+~-][0-9A-Za-z.+~-]+)?$ ]] || {
    echo "некорректная версия: '$v' (ожидается X.Y.Z[+~-suffix])" >&2
    exit 1
  }
}

# channel_deb_version <channel> <version>: deb-версия без ревизии.
# stable → 0.1.0; unstable → 0.1.0~dev.
channel_deb_version() {
  case "$1" in
    stable) printf '%s' "$2" ;;
    unstable) printf '%s~dev' "$2" ;;
    *) echo "неизвестный канал: $1" >&2; exit 1 ;;
  esac
}

# tap_ver <version> <revision>: rev=1 -> 0.1.0, rev>1 -> 0.1.0.2.
tap_ver() {
  if [ "${2:-1}" -gt 1 ]; then
    printf '%s.%s' "$1" "$2"
  else
    printf '%s' "$1"
  fi
}

# run_id: <run_number>-<sha7> для staging/signed.
run_id() {
  if [ -n "${RUN_ID:-}" ]; then
    printf '%s' "$RUN_ID"
    return
  fi
  local num="${GITHUB_RUN_NUMBER:-0}" sha="${GITHUB_SHA:-}"
  if [ -z "$sha" ] && command -v git >/dev/null 2>&1; then
    sha="$(git -C "$PROJECT_SRC" rev-parse HEAD 2>/dev/null || true)"
  fi
  printf '%s-%s' "$num" "${sha:0:7}"
}

# max_deb_rev <deb-version-base>: максимальная ревизия из имён .deb на stdin.
# Имена: s3proxy_X.Y.Z-R_arch.deb / s3proxy_X.Y.Z~dev-R_arch.deb.
max_deb_rev() {
  local base="$1"
  awk -v pkg="$PROJECT" -v base="$base" '
    {
      n = $0
      sub(/.*\//, "", n)
      if (substr(n, 1, length(pkg) + 1) != pkg "_") next
      n = substr(n, length(pkg) + 2)
      split(n, parts, "_")
      v = parts[1]
      if (v !~ ("^" base "-[0-9]+$")) next
      sub(/.*-/, "", v)
      r = v + 0
      if (r > max) max = r
    }
    END { print max + 0 }
  '
}

# max_apk_rev <pkgver>: максимальная pkgrel из имён .apk на stdin.
# Имена в live: s3proxy-X.Y.Z-rR.apk (старые — с суффиксом арки: ...-rR-arch.apk).
max_apk_rev() {
  local pkgver="$1"
  awk -v pkg="$PROJECT" -v pkgver="$pkgver" '
    {
      n = $0
      sub(/.*\//, "", n)
      if (substr(n, 1, length(pkg) + 1) != pkg "-") next
      n = substr(n, length(pkg) + 2)
      sub(/\.apk$/, "", n)
      # суффикс арки остался у файлов, загруженных старым пайплайном
      if (n ~ /-(x86_64|aarch64|noarch|all)$/) sub(/-[^-]+$/, "", n)
      if (match(n, "-r[0-9]+$") == 0) next
      rest = substr(n, 1, RSTART - 1)
      if (rest != pkgver) next
      rev = substr(n, RSTART + 2)
      r = rev + 0
      if (r > max) max = r
    }
    END { print max + 0 }
  '
}

# max_tap_rev <version>: максимальная ревизия из имён tap-тарболлов на stdin.
# Имена: s3proxy-X.Y.Z-darwin-*.tar.gz (rev=1) или X.Y.Z.R (rev=R).
max_tap_rev() {
  local ver="$1"
  awk -v pkg="$PROJECT" -v ver="$ver" '
    {
      n = $0
      sub(/.*\//, "", n)
      if (n !~ /\.tar\.gz$/) next
      if (substr(n, 1, length(pkg) + 1) != pkg "-") next
      n = substr(n, length(pkg) + 2)
      p = index(n, "-darwin-")
      if (p == 0) next
      v = substr(n, 1, p - 1)
      if (v == ver) {
        if (max < 1) max = 1
        next
      }
      if (index(v, ver ".") == 1) {
        r = substr(v, length(ver) + 2)
        if (r !~ /^[0-9]+$/) next
        if (r + 0 > max) max = r + 0
      }
    }
    END { print max + 0 }
  '
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || { echo "не найдена команда: $1" >&2; exit 1; }
}
