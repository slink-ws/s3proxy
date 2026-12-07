#!/usr/bin/env bash
# release/ci/s3.sh — тонкая обёртка над API repo-pub (curl + jq).
#
#   s3.sh require-token <build|sign|publish|prune>
#   s3.sh plan <staging|signed> <file>...
#   s3.sh upload <staging|signed> <relpath>...
#   s3.sh download-plan <staging|signed> [prefix]
#   s3.sh fetch <staging|signed> <destdir> [prefix]
#   s3.sh publish <repo>
#   s3.sh list <prefix> [publish|prune|sign]
#   s3.sh delete <key>...
#
# env: PROJECT (s3proxy), RUN (или RUN_ID), REPO_PUB_URL,
#      REPO_PUB_TOKEN_BUILD/SIGN/PUBLISH/PRUNE, DRY_RUN=1.
#
# Файлы в upload задаются относительно текущего каталога и становятся ключами
# `<stage>/<project>/<run>/<relpath>`; для signed relpath должен начинаться с
# `<repo>/` (apt/, apk/, tap/). Токены и presigned URL передаются curl через
# конфиг на stdin, поэтому не попадают в argv.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

need_cmd curl
# jq на Linux-образах есть; на macOS-раннере допускается fallback на python3.
# Сами фильтры — в release/ci/jq_compat.py (только когда jq недоступен).
if ! command -v jq >/dev/null 2>&1; then
  if command -v python3 >/dev/null 2>&1; then
    jq() { python3 "$CI_DIR/jq_compat.py" "$@"; }
  else
    echo "s3: нужен jq или python3" >&2
    exit 1
  fi
fi

# Портативные sha256/размер: GNU coreutils на Linux, BSD-утилиты на macOS.
file_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

file_size() {
  if stat -c %s "$1" >/dev/null 2>&1; then
    stat -c %s "$1"
  else
    stat -f %z "$1"
  fi
}

PROJECT="${PROJECT:-s3proxy}"
RUN="${RUN:-$(run_id)}"
DRY_RUN="${DRY_RUN:-0}"
TOKEN=""

die() { echo "s3: $*" >&2; exit 1; }

role_token() {
  case "$1" in
    build) printf '%s' "${REPO_PUB_TOKEN_BUILD:-}" ;;
    sign) printf '%s' "${REPO_PUB_TOKEN_SIGN:-}" ;;
    publish) printf '%s' "${REPO_PUB_TOKEN_PUBLISH:-}" ;;
    prune) printf '%s' "${REPO_PUB_TOKEN_PRUNE:-}" ;;
    *) die "неизвестная роль: $1" ;;
  esac
}

require_role() {
  local role="$1" tok
  tok="$(role_token "$role")"
  if [ -z "$tok" ]; then
    if [ "$DRY_RUN" = 1 ]; then
      TOKEN="dry-run"
      return 0
    fi
    die "нет токена роли $role (REPO_PUB_TOKEN_$(printf '%s' "$role" | tr '[:lower:]' '[:upper:]'))"
  fi
  TOKEN="$tok"
}

stage_role() {
  case "$1" in
    staging) printf 'build' ;;
    signed) printf 'sign' ;;
    *) die "stage должен быть staging или signed: '$1'" ;;
  esac
}

# download-plan разрешён ролям sign и publish (build staging не читает).
require_download_role() {
  local tok
  tok="$(role_token sign)"
  if [ -n "$tok" ]; then TOKEN="$tok"; return 0; fi
  tok="$(role_token publish)"
  if [ -n "$tok" ]; then TOKEN="$tok"; return 0; fi
  if [ "$DRY_RUN" = 1 ]; then TOKEN="dry-run"; return 0; fi
  die "для чтения нужен REPO_PUB_TOKEN_SIGN или REPO_PUB_TOKEN_PUBLISH"
}

# api_call <path> <json> [outfile]: реальный POST к API (без учёта DRY_RUN).
api_call() {
  local path="$1" body="$2" out="${3:-}"
  local req rc=0
  req="$(mktemp "${TMPDIR:-/tmp}/s3req.XXXXXX")"
  printf '%s' "$body" > "$req"
  {
    printf 'header = "Authorization: Bearer %s"\n' "$TOKEN"
    printf 'header = "Content-Type: application/json"\n'
    printf 'url = "%s%s"\n' "$REPO_PUB_URL" "$path"
    printf 'data-binary = "@%s"\n' "$req"
  } | if [ -n "$out" ]; then
        curl -sS --fail-with-body -o "$out" -K -
      else
        curl -sS --fail-with-body -K -
      fi || rc=$?
  rm -f "$req"
  if [ "$rc" -ne 0 ]; then
    # --fail-with-body уже напечатал тело ответа (в out или stdout).
    echo "s3: запрос $path завершился ошибкой (curl rc=$rc)" >&2
    exit "$rc"
  fi
}

# api_post <path> <json> [outfile]: мутация (upload-plan/publish/delete).
# В DRY_RUN печатает запрос и возвращает заглушку, ничего не отправляя.
api_post() {
  local path="$1" body="$2" out="${3:-}"
  if [ "$DRY_RUN" = 1 ]; then
    printf 'DRY_RUN POST %s%s\n%s\n' "$REPO_PUB_URL" "$path" "$body" >&2
    printf '{"dry_run":true,"files":[]}'
    return 0
  fi
  api_call "$path" "$body" "$out"
}

# files_json <relpath>... — массив {path,size,sha256} для upload-plan.
files_json() {
  local f size sha
  local items=()
  [ $# -gt 0 ] || die "не переданы файлы"
  for f in "$@"; do
    [ -f "$f" ] || die "нет файла: $f"
    size="$(file_size "$f")"
    sha="$(file_sha256 "$f")"
    items+=("$(jq -nc --arg p "$f" --argjson s "$size" --arg h "$sha" \
      '{path:$p,size:$s,sha256:$h}')")
  done
  printf '%s\n' "${items[@]}" | jq -s .
}

# presign_put <url> <headers-json> <file>
presign_put() {
  local url="$1" headers="$2" file="$3" rc=0
  if [ "$DRY_RUN" = 1 ]; then
    printf 'DRY_RUN PUT %s (%s)\n' "$url" "$file" >&2
    return 0
  fi
  {
    printf 'url = "%s"\n' "$url"
    printf 'request = "PUT"\n'
    printf 'upload-file = "%s"\n' "$file"
    printf '%s' "$headers" | jq -r 'to_entries[] | "header = \"\(.key): \(.value)\""'
  } | curl -sS --fail-with-body -o /dev/null -K - || rc=$?
  [ "$rc" -eq 0 ] || die "PUT не удался для $file (curl rc=$rc)"
}

# presign_get <url> <outfile>
presign_get() {
  local url="$1" out="$2"
  if [ "$DRY_RUN" = 1 ]; then
    printf 'DRY_RUN GET %s\n' "$url" >&2
    return 0
  fi
  printf 'url = "%s"\n' "$url" | curl -sS --fail-with-body -o "$out" -K -
}

cmd_plan() {
  local stage="${1:?stage}"; shift
  [ $# -gt 0 ] || die "plan: не переданы файлы"
  require_role "$(stage_role "$stage")"
  local files
  files="$(files_json "$@")"
  api_post /v1/upload-plan \
    "$(jq -nc --arg p "$PROJECT" --arg r "$RUN" --arg s "$stage" \
      --argjson f "$files" '{project:$p,run:$r,stage:$s,files:$f}')"
}

# verify_uploaded <stage> <relpath>: скачать и сверить sha256 (роль sign).
verify_uploaded() {
  local stage="$1" rel="$2"
  local plan key url tmp sha want
  local base="$stage/$PROJECT/$RUN/"
  plan="$(api_post /v1/download-plan \
    "$(jq -nc --arg p "$PROJECT" --arg r "$RUN" --arg s "$stage" \
      '{project:$p,run:$r,stage:$s}')")"
  key="$base$rel"
  url="$(printf '%s' "$plan" | jq -r --arg k "$key" '.files[]? | select(.key==$k) | .url' | head -n1)"
  [ -n "$url" ] || die "verify: $key не найден в staging/signed"
  tmp="$(mktemp "${TMPDIR:-/tmp}/s3verify.XXXXXX")"
  presign_get "$url" "$tmp"
  want="$(file_sha256 "$rel")"
  sha="$(file_sha256 "$tmp")"
  rm -f "$tmp"
  [ "$sha" = "$want" ] || die "verify: sha256 не совпал для $rel ($sha != $want)"
}

cmd_upload() {
  local stage="${1:?stage}"; shift
  [ $# -gt 0 ] || die "upload: не переданы файлы"
  require_role "$(stage_role "$stage")"
  local files plan count i key url headers rel
  files="$(files_json "$@")"
  plan="$(api_post /v1/upload-plan \
    "$(jq -nc --arg p "$PROJECT" --arg r "$RUN" --arg s "$stage" \
      --argjson f "$files" '{project:$p,run:$r,stage:$s,files:$f}')")"
  count="$(printf '%s' "$plan" | jq '.files | length')"
  if [ "$DRY_RUN" = 1 ]; then
    echo "DRY_RUN: upload $count файлов пропущен"
    return 0
  fi
  [ "$count" -eq "$#" ] || die "upload-plan вернул $count URL на $# файлов"
  for i in $(seq 0 $((count - 1))); do
    key="$(printf '%s' "$plan" | jq -r ".files[$i].key")"
    url="$(printf '%s' "$plan" | jq -r ".files[$i].url")"
    headers="$(printf '%s' "$plan" | jq -c ".files[$i].headers")"
    rel="${key#"$stage/$PROJECT/$RUN/"}"
    presign_put "$url" "$headers" "$rel"
    echo "uploaded: $key"
    if [ "$stage" = signed ]; then
      verify_uploaded "$stage" "$rel"
      echo "verified: $rel"
    fi
  done
  if [ "$stage" = staging ]; then
    echo "verify: staging не читается build-ролью; sha256 сверяет sign-джоба (fetch + sha256sum -c)" >&2
  fi
}

cmd_download_plan() {
  local stage="${1:?stage}" prefix="${2:-}"
  require_download_role
  api_post /v1/download-plan \
    "$(jq -nc --arg p "$PROJECT" --arg r "$RUN" --arg s "$stage" --arg x "$prefix" \
      '{project:$p,run:$r,stage:$s,prefix:$x}')"
}

cmd_fetch() {
  local stage="${1:?stage}" dest="${2:?destdir}" prefix="${3:-}"
  local plan base key rel url n i
  plan="$(cmd_download_plan "$stage" "$prefix")"
  base="$stage/$PROJECT/$RUN/"
  n="$(printf '%s' "$plan" | jq '.files | length')"
  if [ "$DRY_RUN" = 1 ]; then
    echo "DRY_RUN: fetch $n файлов пропущен"
    return 0
  fi
  if [ "$n" -eq 0 ]; then
    echo "fetch: ничего не найдено в $base"
    return 0
  fi
  mkdir -p "$dest"
  for i in $(seq 0 $((n - 1))); do
    key="$(printf '%s' "$plan" | jq -r ".files[$i].key")"
    rel="${key#"$base"}"
    url="$(printf '%s' "$plan" | jq -r ".files[$i].url")"
    mkdir -p "$dest/$(dirname "$rel")"
    presign_get "$url" "$dest/$rel"
    echo "fetched: $rel"
  done
  # Сверка sha256, если в выгрузке есть SHA256SUMS.
  local sums
  sums="$(find "$dest" -name SHA256SUMS -type f | head -n1)"
  if [ -n "$sums" ]; then
    ( cd "$(dirname "$sums")" && sha256sum -c SHA256SUMS )
    echo "verified: $(dirname "$sums")"
  else
    echo "verify: SHA256SUMS не найден, sha256 не сверялся" >&2
  fi
}

cmd_publish() {
  local repo="${1:?repo}"
  require_role publish
  local resp tmp
  tmp="$(mktemp "${TMPDIR:-/tmp}/s3pub.XXXXXX")"
  if resp="$(api_post /v1/publish \
      "$(jq -nc --arg p "$PROJECT" --arg r "$RUN" --arg repo "$repo" \
        '{project:$p,run:$r,repo:$repo}')" 2>"$tmp")"; then
    rm -f "$tmp"
    echo "publish $repo: copied=$(printf '%s' "$resp" | jq -r '.copied // "dry"') skipped=$(printf '%s' "$resp" | jq -r '.skipped // 0') objects=$(printf '%s' "$resp" | jq -r '.objects // "dry"')"
    return 0
  fi
  if grep -q '"conflicts"' <<<"${resp:-}"; then
    echo "publish $repo: конфликт (иммутабельный live):" >&2
    printf '%s' "$resp" | jq -r '.conflicts[]?' >&2
  else
    cat "$tmp" >&2
    [ -n "$resp" ] && printf '%s\n' "$resp" >&2
  fi
  rm -f "$tmp"
  exit 1
}

cmd_list() {
  local prefix="${1:?prefix}" role="${2:-publish}" resp
  require_role "$role"
  # list — чтение, поэтому DRY_RUN его не подменяет: запрос уходит в API всегда.
  resp="$(api_call /v1/list "$(jq -nc --arg p "$prefix" '{prefix:$p}')")"
  printf '%s' "$resp" | jq -r '.objects[]?.key'
}

cmd_delete() {
  [ $# -gt 0 ] || die "delete: не переданы ключи"
  require_role prune
  local batch=200 n=0 keys=()
  for k in "$@"; do
    keys+=("$k")
    n=$((n + 1))
    if [ "$n" -eq "$batch" ]; then
      _delete_batch "${keys[@]}"
      keys=(); n=0
    fi
  done
  [ "$n" -gt 0 ] && _delete_batch "${keys[@]}"
  return 0
}

_delete_batch() {
  local body resp
  body="$(printf '%s\n' "$@" | jq -R . | jq -s '{keys:.}')"
  resp="$(api_post /v1/delete "$body")"
  if [ "$DRY_RUN" = 1 ]; then
    return 0
  fi
  echo "deleted: $(printf '%s' "$resp" | jq -r '.deleted // 0') (versions $(printf '%s' "$resp" | jq -r '.versions // 0'))"
}

main() {
  local cmd="${1:-}"
  [ -n "$cmd" ] || { sed -n '2,/^set -euo/p' "$0" | sed -n 's/^# //p' >&2; exit 1; }
  shift || true
  case "$cmd" in
    require-token) require_role "${1:?role}"; echo "token ok: $1" ;;
    plan) cmd_plan "$@" ;;
    upload) cmd_upload "$@" ;;
    download-plan) cmd_download_plan "$@" ;;
    fetch) cmd_fetch "$@" ;;
    publish) cmd_publish "$@" ;;
    list) cmd_list "$@" ;;
    delete) cmd_delete "$@" ;;
    -h|--help|help) sed -n '2,/^set -euo/p' "$0" | sed -n 's/^# //p' ;;
    *) die "неизвестная команда: $cmd" ;;
  esac
}

main "$@"
