#!/usr/bin/env bash
# to-gitea.sh — base64 для Gitea Secrets и копирование в буфер обмена.
#
#   ./keys/to-gitea.sh --gpg     — REPO_GPG_KEY (приватный GPG slink.asc)
#   ./keys/to-gitea.sh --apk     — APK_SIGN_KEY (приватный slink-apk.rsa)
#   ./keys/to-gitea.sh --both    — оба по очереди (Enter между ними)
#
#   --print                      — не копировать, вывести base64 в stdout
#   --out DIR                    — каталог с приватными ключами (по умолчанию
#                                  каталог этого скрипта)
#
# Значения не печатаются в терминал (кроме --print) и не попадают в argv:
# буфер обмена получает данные через stdin.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT="$HERE"
MODE=""
PRINT=0

usage() {
  sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//' | sed '/^$/d'
}

die() { echo "to-gitea: $*" >&2; exit 1; }
log() { echo "to-gitea: $*" >&2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --gpg | --apk | --both) MODE="${1#--}" ;;
    --print) PRINT=1 ;;
    --out)
      [ $# -ge 2 ] || die "для --out нужен каталог"
      OUT="$2"
      shift
      ;;
    -h | --help) usage; exit 0 ;;
    *) die "неизвестный аргумент: $1 (см. --help)" ;;
  esac
  shift
done

[ -n "$MODE" ] || { usage >&2; exit 2; }

GPG_SECRET="$OUT/slink.asc"
APK_SECRET="$OUT/slink-apk.rsa"

# base64 одной строкой: openssl -A не переносит строки.
b64() {
  if command -v openssl >/dev/null 2>&1; then
    openssl base64 -A <"$1"
    return
  fi
  base64 <"$1" | tr -d '\n'
}

clipboard_cmd() {
  if command -v pbcopy >/dev/null 2>&1; then
    printf 'pbcopy'
  elif command -v wl-copy >/dev/null 2>&1; then
    printf 'wl-copy'
  elif command -v xclip >/dev/null 2>&1; then
    printf 'xclip -selection clipboard'
  elif command -v xsel >/dev/null 2>&1; then
    printf 'xsel --clipboard --input'
  fi
}

copy_or_print() {
  local name=$1 file=$2
  [ -f "$file" ] || die "нет файла $file (сначала generate.sh)"
  [ -s "$file" ] || die "файл $file пуст"

  local value
  value="$(b64 "$file")"
  [ -n "$value" ] || die "base64 пустой для $file"

  if [ "$PRINT" = 1 ]; then
    printf '%s' "$value"
    return 0
  fi

  local cmd
  cmd="$(clipboard_cmd)"
  if [ -z "$cmd" ]; then
    log "буфер обмена недоступен (нет pbcopy/wl-copy/xclip/xsel)"
    log "используйте --print и перенаправьте вывод в файл"
    return 1
  fi
  printf '%s' "$value" | $cmd
  log "$name скопирован в буфер ($(wc -c <"$file" | tr -d ' ') байт → base64)"
}

copy_gpg() {
  copy_or_print "REPO_GPG_KEY" "$GPG_SECRET" || return 1
  [ "$PRINT" = 1 ] || log "Gitea → Settings → Actions → Secrets → REPO_GPG_KEY"
}

copy_apk() {
  copy_or_print "APK_SIGN_KEY" "$APK_SECRET" || return 1
  [ "$PRINT" = 1 ] || log "Gitea → Settings → Actions → Secrets → APK_SIGN_KEY"
}

case "$MODE" in
  gpg) copy_gpg ;;
  apk) copy_apk ;;
  both)
    [ "$PRINT" = 0 ] || die "--both несовместим с --print"
    copy_gpg
    if [ -t 0 ]; then
      printf 'to-gitea: вставь REPO_GPG_KEY в Gitea и нажми Enter...' >&2
      IFS= read -r _
    fi
    copy_apk
    ;;
esac
