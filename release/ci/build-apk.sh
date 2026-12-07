#!/usr/bin/env bash
# release/ci/build-apk.sh — собрать Alpine-пакеты s3proxy (x86_64 + aarch64).
# env: VERSION, REV (default 1), ARCHS (default "x86_64 aarch64"), OUT;
#      ключ ~/.abuild/slink-apk.rsa.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
need_cmd abuild
need_cmd git
need_cmd go

VERSION="${VERSION:-$(project_version)}"
validate_version "$VERSION"
REV="${REV:-1}"
ARCHS="${ARCHS:-x86_64 aarch64}"
OUT="${OUT:-$REL_ROOT/dist}"
KEY="${HOME}/.abuild/$APK_KEY_NAME"
[ -f "$KEY" ] || { echo "нет ключа abuild: $KEY (запусти import-secrets.sh --apk)" >&2; exit 1; }

# abuild в конце (`abuild -P`) строит индекс через apk index и проверяет
# подписи пакетов по /etc/apk/keys. Публичный ключ туда кладёт `abuild-keygen -i`;
# import-secrets.sh кладёт его только в ~/.abuild, поэтому доустанавливаем.
PUB="$KEY.pub"
[ -f "$PUB" ] || { echo "нет публичного ключа abuild: $PUB" >&2; exit 1; }
trusted="/etc/apk/keys/$(basename "$KEY").pub"
if [ ! -f "$trusted" ]; then
  sudo -n install -Dm644 "$PUB" "$trusted" 2>/dev/null ||
    { echo "не удалось положить $PUB в /etc/apk/keys (нужен root/sudo)" >&2; exit 1; }
fi
export PACKAGER="${PACKAGER:-s3proxy <repo@slink.ws>}"
mkdir -p "$OUT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
SRCDEST="$WORK/srcdest"
REPODEST="$WORK/repo"
PKGDIR="$WORK/pkg"
mkdir -p "$SRCDEST" "$PKGDIR"

# Исходники: только tracked-файлы. Для локальной сборки без git — tar с исключениями.
if [ "${USE_GIT_ARCHIVE:-1}" = "1" ] && \
   git -C "$PROJECT_SRC" rev-parse --git-dir >/dev/null 2>&1; then
  git -C "$PROJECT_SRC" archive --format=tar.gz \
    --prefix="s3proxy-$VERSION/" -o "$SRCDEST/s3proxy-$VERSION.tar.gz" HEAD
else
  mkdir -p "$WORK/src/s3proxy-$VERSION"
  tar --exclude=.git --exclude=__example__ --exclude=release/dist \
      --exclude=release/keys --exclude=release/.work \
      -C "$PROJECT_SRC" -cf - . \
    | tar -C "$WORK/src/s3proxy-$VERSION" -xf -
  tar -C "$WORK/src" -czf "$SRCDEST/s3proxy-$VERSION.tar.gz" "s3proxy-$VERSION"
fi

cp "$REL_ROOT/apk/APKBUILD" "$PKGDIR/APKBUILD"
sed -i "s/^pkgver=.*/pkgver=$VERSION/" "$PKGDIR/APKBUILD"
sed -i "s/^pkgrel=.*/pkgrel=$REV/" "$PKGDIR/APKBUILD"
ln -sf "$SRCDEST/s3proxy-$VERSION.tar.gz" "$PKGDIR/s3proxy-$VERSION.tar.gz"

(
  cd "$PKGDIR"
  SRCDEST="$SRCDEST" abuild checksum
)

for arch in $ARCHS; do
  rm -rf "$REPODEST"
  mkdir -p "$REPODEST"
  (
    cd "$PKGDIR"
    # CHOST/CTARGET выставляем только под целевой arch прямо на вызове abuild,
    # чтобы одиночная сборка (ARCHS=x86_64) не унаследовала env предыдущей арки.
    if [ "$arch" = aarch64 ]; then
      CHOST=aarch64-alpine-linux-musl CTARGET=aarch64-alpine-linux-musl \
        SRCDEST="$SRCDEST" REPODEST="$REPODEST" \
        PACKAGER_PRIVKEY="$KEY" \
        abuild -d -P "$REPODEST"
    else
      SRCDEST="$SRCDEST" REPODEST="$REPODEST" \
        PACKAGER_PRIVKEY="$KEY" \
        abuild -d -P "$REPODEST"
    fi
  )
  apkfile="$(find "$REPODEST" -type f -name "s3proxy-$VERSION-r$REV.apk" | head -n1)"
  [ -n "$apkfile" ] || { echo "abuild не создал s3proxy-$VERSION-r$REV.apk для $arch" >&2; exit 1; }
  install -m 0644 "$apkfile" "$OUT/s3proxy-$VERSION-r$REV-$arch.apk"
  echo "built: $OUT/s3proxy-$VERSION-r$REV-$arch.apk"
done
