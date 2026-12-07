#!/usr/bin/env bash
# release/ci/apk-index.sh <suite> <apkdir> [outdir]
#
# Собирает Alpine-репозиторий в outdir/apk для загрузки в signed:
#   apk/<suite>/<arch>/<pkg>-<ver>-r<rel>.apk
#   apk/<suite>/<arch>/APKINDEX.tar.gz (подписан abuild-ключом)
#   apk/slink-apk.rsa.pub
#
# Старый APKINDEX берётся из публичного live ($APK_BASE_URL/<suite>/<arch>/);
# 404 = пусто. Новые записи заменяют прежние с тем же pkgver.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

SUITE="${1:?usage: apk-index.sh <suite> <apkdir> [outdir]}"
APKDIR="${2:?usage: apk-index.sh <suite> <apkdir> [outdir]}"
OUTDIR="${3:-${APK_OUT:-$PWD/out}}"
ARCHES="${APK_ARCHES:-x86_64 aarch64}"
PKG="${APK_PACKAGES%% *}"

case " $APK_SUITES " in *" $SUITE "*) ;; *) echo "SUITE=$SUITE не входит в APK_SUITES='$APK_SUITES'" >&2; exit 1 ;; esac
[ -d "$APKDIR" ] || { echo "нет каталога с apk: $APKDIR" >&2; exit 1; }

if command -v apk.static >/dev/null 2>&1; then
  APK=apk.static
elif command -v apk >/dev/null 2>&1; then
  APK=apk
else
  echo "нужен apk или apk.static (apk-tools)" >&2
  exit 1
fi
need_cmd abuild-sign
need_cmd curl
need_cmd tar

KEY="${HOME}/.abuild/$APK_KEY_NAME"
[ -f "$KEY" ] || { echo "нет ключа abuild: $KEY (import-secrets.sh --apk)" >&2; exit 1; }

ROOT="$OUTDIR/apk"
rm -rf "$ROOT"
mkdir -p "$ROOT"

# filter_old <pkgver> <old-index> <arch> <filter> <allowlist>
# Убирает записи P:pkg с тем же pkgver (их пересоберёт apk index) и, если
# filter=1, записи, чьего .apk уже нет в live/<suite>/<arch>/.
filter_old() {
  awk -v pkg="$PKG" -v ver="$1" -v filter="$4" -v allowfile="$5" '
    function f(rec, name,   n, i, lines) {
      n = split(rec, lines, "\n")
      for (i = 1; i <= n; i++)
        if (index(lines[i], name ":") == 1) return substr(lines[i], length(name) + 2)
      return ""
    }
    BEGIN {
      # allowlist читаем построчно (RS="\n"), затем переключаемся на stanza-режим.
      RS = "\n"
      if (filter == 1) {
        while ((getline line < allowfile) > 0) if (line != "") allowed[line] = 1
        close(allowfile)
      }
      RS = ""; ORS = "\n\n"
    }
    {
      p = f($0, "P")
      v = f($0, "V")
      if (filter == 1 && p != "") {
        # apk качает пакет по адресу <repo>/<arch>/<P>-<V>.apk (V содержит -rN).
        if (!((p "-" v ".apk") in allowed)) next
      }
      if (p == pkg) {
        base = v
        sub(/-r[0-9]+$/, "", base)
        if (base == ver) next
      }
      print
    }
  ' "$2"
}

for arch in $ARCHES; do
  dir="$ROOT/$SUITE/$arch"
  mkdir -p "$dir"

  # Новые .apk именно этого arch.
  found=0
  for apk in "$APKDIR"/*-"$arch".apk; do
    [ -f "$apk" ] || continue
    # В dist файлы разделены суффиксом арки, в live имя каноническое
    # <pkg>-<ver>-r<rel>.apk: apk строит URL пакета именно так.
    name="$(basename "$apk")"
    install -m 0644 "$apk" "$dir/${name%-"$arch".apk}.apk"
    found=$((found + 1))
  done
  if [ "$found" -eq 0 ]; then
    echo "apk-index: $arch — нет новых .apk, пропуск"
    continue
  fi

  work="$(mktemp -d)"

  # Список текущих live-файлов этого arch: по нему отбрасываем записи
  # APKINDEX на артефакты, удалённые prune-ом. list — роль sign.
  # Если list недоступен — предупреждаем и сохраняем прежнее поведение.
  live_allow="$work/live.list"
  : > "$live_allow"
  live_filter=0
  if "$CI_DIR"/s3.sh list "live/$PROJECT/apk/$SUITE/$arch/" sign > "$work/live.keys" 2>"$work/live.err"; then
    sed "s#^live/$PROJECT/apk/$SUITE/$arch/##" "$work/live.keys" | grep -v '^$' > "$live_allow" || true
    live_filter=1
  else
    echo "apk-index: $arch — не удалось получить live-список (фильтр удалённых записей выключен): $(cat "$work/live.err" 2>/dev/null)" >&2
  fi

  old=""
  url="$APK_BASE_URL/$SUITE/$arch/APKINDEX.tar.gz"
  if curl -fsS -m 60 -o "$work/old.tar.gz" "$url"; then
    tar -xzf "$work/old.tar.gz" -C "$work" APKINDEX 2>/dev/null || true
    if [ -f "$work/APKINDEX" ]; then
      # pkgver берём из имени первого нового файла: <pkg>-<ver>-r<rel>.apk
      base="$(basename "$(find "$dir" -name "*.apk" | head -n1)")"
      pkgver="${base#"${PKG}"-}"
      pkgver="${pkgver%-r*}"
      filter_old "$pkgver" "$work/APKINDEX" "$arch" "$live_filter" "$live_allow" > "$work/APKINDEX.old"
      old="$work/APKINDEX.old"
    fi
  else
    echo "apk-index: $arch — существующий APKINDEX не найден, начинаю с пустого"
  fi

  ( cd "$dir" && \
    if [ -n "$old" ]; then
      if ! "$APK" index --allow-untrusted --output APKINDEX.tar.gz \
            --rewrite-arch "$arch" "$old" ./*.apk; then
        echo "apk-index: $arch — apk index не принял старый APKINDEX, пересобираю без него" >&2
        rm -f APKINDEX.tar.gz
        "$APK" index --allow-untrusted --output APKINDEX.tar.gz \
          --rewrite-arch "$arch" ./*.apk
      fi
    else
      "$APK" index --allow-untrusted --output APKINDEX.tar.gz \
        --rewrite-arch "$arch" ./*.apk
    fi )
  rm -rf "$work"

  PACKAGER_PRIVKEY="$KEY" abuild-sign "$dir/APKINDEX.tar.gz"
  echo "apk-index: $SUITE/$arch ok"
done

# Публичный ключ для клиентов.
if [ -f "$HOME/.abuild/$APK_KEY_NAME.pub" ]; then
  install -m 0644 "$HOME/.abuild/$APK_KEY_NAME.pub" "$ROOT/$APK_KEY_NAME.pub"
elif [ -f "$REL_ROOT/apk/$APK_KEY_NAME.pub" ]; then
  install -m 0644 "$REL_ROOT/apk/$APK_KEY_NAME.pub" "$ROOT/$APK_KEY_NAME.pub"
fi

echo "apk-index: готово $SUITE -> $ROOT"
