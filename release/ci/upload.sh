#!/usr/bin/env bash
# release/ci/upload.sh <stage> [repo] <file>...
#
# Считает sha256 и грузит файлы в S3 через repo-pub (release/ci/s3.sh).
# Относительный путь файла от текущего каталога становится ключом
# <stage>/<project>/<run>/<rel>; для signed он обязан начинаться с <repo>/.
#
#   # staging из корня репозитория
#   release/ci/upload.sh staging dist/*.deb dist/*.tar.gz dist/SHA256SUMS
#   # signed из каталога out/ (там лежит apt/ или apk/)
#   (cd out && ../release/ci/upload.sh signed apt $(find apt -type f))
#
# env: UPLOAD_BASE (по умолчанию PWD), DRY_RUN, RUN/RUN_ID, токены — см. s3.sh.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

stage="${1:-}"
[ -n "$stage" ] || { echo "usage: upload.sh <staging|signed> [repo] <file>..." >&2; exit 1; }
shift

repo=""
if [ "$stage" = signed ]; then
  repo="${1:-}"
  [ -n "$repo" ] || { echo "signed: нужен repo (apt|apk|tap)" >&2; exit 1; }
  shift
elif [ "$stage" != staging ]; then
  echo "stage должен быть staging или signed: '$stage'" >&2
  exit 1
fi

[ $# -gt 0 ] || { echo "не переданы файлы" >&2; exit 1; }

base="${UPLOAD_BASE:-$PWD}"
cd "$base"

rels=()
for f in "$@"; do
  case "$f" in
    /*) rel="${f#"$base"/}" ;;
    *) rel="$f" ;;
  esac
  case "$rel" in
    /*) echo "файл вне UPLOAD_BASE ($base): $f" >&2; exit 1 ;;
  esac
  [ -f "$rel" ] || { echo "нет файла: $rel (UPLOAD_BASE=$base)" >&2; exit 1; }
  if [ -n "$repo" ]; then
    case "$rel" in
      "$repo"/*) ;;
      *) echo "signed: путь '$rel' должен начинаться с '$repo/'" >&2; exit 1 ;;
    esac
  fi
  rels+=("$rel")
done

exec "$CI_DIR/s3.sh" upload "$stage" "${rels[@]}"
