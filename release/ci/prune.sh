#!/usr/bin/env bash
# release/ci/prune.sh — ротация live-артефактов s3proxy (роль prune).
#
# Политика: для каждого пакета текущую версию храним в KEEP_CUR_REVS ревизиях,
# две предыдущие версии — по одной ревизии. Индексы (Packages/Release/APKINDEX)
# не трогаем: их пересобирает sign→publish.
#
# env: PROJECT, SUITES, KEEP_CUR_REVS=3, KEEP_PREV_VERS=2,
#      REPO_PUB_TOKEN_PRUNE, DRY_RUN.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

KEEP_CUR_REVS="${KEEP_CUR_REVS:-3}"
KEEP_PREV_VERS="${KEEP_PREV_VERS:-2}"

# keep_or_delete: stdin — строки pkg<TAB>ver<TAB>rev<TAB>key, вывод — ключи на удаление.
# Единица ретенции — ревизия, а не файл: все архитектуры одной ревизии
# сохраняются или удаляются вместе. Поэтому счётчик ревизий инкрементируется
# только при смене номера ревизии, а не на каждой строке-файле.
keep_or_delete() {
  sort -t $'\t' -k1,1 -k2,2Vr -k3,3nr | awk -F '\t' -v cur="$KEEP_CUR_REVS" -v prev="$KEEP_PREV_VERS" '
    {
      pkg = $1; ver = $2; rev = $3; key = $4
      if (pkg != cpkg) { cpkg = pkg; vrank = 0; cver = ""; rcount = 0; crev = "" }
      if (ver != cver) { cver = ver; vrank++; rcount = 0; crev = "" }
      if (rev != crev) { crev = rev; rcount++ }
      if (vrank > prev + 1) { print key; next }
      limit = (vrank == 1) ? cur : 1
      if (rcount > limit) print key
    }
  '
}

prune_deb() {
  local suite="$1" keys base pkg vr ver rev
  local rows=()
  keys="$("$CI_DIR"/s3.sh list "live/$PROJECT/apt/pool/$suite/" prune)" || return 0
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    base="${key##*/}"
    case "$base" in *.deb) ;; *) continue ;; esac
    [[ "$base" =~ ^([^_]+)_(.+)_([^.]+)\.deb$ ]] || continue
    pkg="${BASH_REMATCH[1]}"
    vr="${BASH_REMATCH[2]}"
    rev="${vr##*-}"
    ver="${vr%-*}"
    [[ "$rev" =~ ^[0-9]+$ ]] || continue
    rows+=("$pkg"$'\t'"$ver"$'\t'"$rev"$'\t'"$key")
  done <<< "$keys"
  [ ${#rows[@]} -gt 0 ] || return 0
  local doomed
  doomed="$(printf '%s\n' "${rows[@]}" | keep_or_delete)"
  [ -n "$doomed" ] || { echo "prune apt/$suite: нечего удалять"; return 0; }
  echo "prune apt/$suite:"; printf '%s\n' "$doomed"
  # shellcheck disable=SC2086
  "$CI_DIR"/s3.sh delete $doomed
}

prune_apk() {
  local suite="$1" arch="$2" keys base ver rev
  local rows=()
  keys="$("$CI_DIR"/s3.sh list "live/$PROJECT/apk/$suite/$arch/" prune)" || return 0
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    base="${key##*/}"
    case "$base" in *.apk) ;; *) continue ;; esac
    # Каноническое имя: <pkg>-<ver>-r<rel>.apk. Старые файлы с суффиксом арки
    # (<pkg>-<ver>-r<rel>-<arch>.apk) тоже учитываем, чтобы их вычистило.
    base="${base%.apk}"
    case "$base" in
      *-x86_64|*-aarch64|*-noarch|*-all) base="${base%-*}" ;;
    esac
    [[ "$base" =~ ^"$PROJECT"-(.+)-r([0-9]+)$ ]] || continue
    ver="${BASH_REMATCH[1]}"
    rev="${BASH_REMATCH[2]}"
    rows+=("$PROJECT"$'\t'"$ver"$'\t'"$rev"$'\t'"$key")
  done <<< "$keys"
  [ ${#rows[@]} -gt 0 ] || return 0
  local doomed
  doomed="$(printf '%s\n' "${rows[@]}" | keep_or_delete)"
  [ -n "$doomed" ] || { echo "prune apk/$suite/$arch: нечего удалять"; return 0; }
  echo "prune apk/$suite/$arch:"; printf '%s\n' "$doomed"
  # shellcheck disable=SC2086
  "$CI_DIR"/s3.sh delete $doomed
}

main() {
  for suite in $SUITES; do
    prune_deb "$suite"
  done
  for suite in $APK_SUITES; do
    for arch in $APK_ARCHES; do
      prune_apk "$suite" "$arch"
    done
  done
  echo "prune: готово (KEEP_CUR_REVS=$KEEP_CUR_REVS KEEP_PREV_VERS=$KEEP_PREV_VERS)"
}

# При source (например, из prune_test.sh) только определяем функции, main не запускаем.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
