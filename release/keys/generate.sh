#!/usr/bin/env bash
# generate.sh — сгенерировать ключи подписи s3proxy.
#
#   ./keys/generate.sh            — создать отсутствующие ключи
#   ./keys/generate.sh --force    — пересоздать ключи с нуля (необратимо)
#   ./keys/generate.sh --out DIR  — каталог для приватных файлов
#
# SSH-ключ не нужен: публикация идёт через S3 + repo-pub. Нужны только
# GPG-ключ apt (slink) и RSA-ключ apk (slink-apk.rsa).
#
# Требования: gpg, openssl, base64.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REL_ROOT="$(cd "$HERE/.." && pwd)"
OUT="$HERE"
FORCE=0

usage() {
  sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//' | sed '/^$/d'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --force) FORCE=1 ;;
    --out)
      [ $# -ge 2 ] || { echo "generate.sh: для --out нужен каталог" >&2; exit 2; }
      OUT="$2"
      shift
      ;;
    -h | --help) usage; exit 0 ;;
    *) echo "generate.sh: неизвестный аргумент: $1" >&2; exit 2 ;;
  esac
  shift
done

die() { echo "generate.sh: $*" >&2; exit 1; }

for c in gpg openssl base64; do
  command -v "$c" >/dev/null || die "не найдена команда: $c"
done

umask 077
mkdir -p "$OUT" "$REL_ROOT/apt" "$REL_ROOT/apk"

if [ "$FORCE" = 1 ]; then
  echo "generate.sh: --force, удаляю старые ключи в $OUT" >&2
  rm -rf "$OUT/gpg" \
    "$OUT/slink.asc" "$OUT/slink.gpg" "$OUT/slink.asc.pub" \
    "$OUT/slink-apk.rsa" "$OUT/slink-apk.rsa.pub" "$OUT/secrets.env"
fi

# ── GPG (apt) ───────────────────────────────────────────────────────────────

export GNUPGHOME="$OUT/gpg"
mkdir -p "$GNUPGHOME"
chmod 700 "$GNUPGHOME"

if gpg --batch --list-secret-keys --with-colons 2>/dev/null | grep -q '^sec:'; then
  echo "generate.sh: GPG-ключ уже есть в $GNUPGHOME"
else
  echo "generate.sh: генерирую GPG-ключ slink (rsa4096, sign-only, без пароля)"
  gpg --batch --pinentry-mode loopback --passphrase '' \
    --quick-generate-key 'slink <repo@slink.ws>' rsa4096 sign 0
fi

gpg --batch --armor --export-secret-keys >"$OUT/slink.asc"
gpg --batch --export >"$OUT/slink.gpg"
gpg --batch --armor --export >"$OUT/slink.asc.pub"
fpr="$(gpg --batch --with-colons --list-keys 2>/dev/null | awk -F: '/^fpr:/ {print $10; exit}')"
[ -n "$fpr" ] || die "не удалось определить fingerprint GPG-ключа"

# ── RSA (apk) ───────────────────────────────────────────────────────────────

if [ -f "$OUT/slink-apk.rsa" ]; then
  echo "generate.sh: RSA-ключ apk уже есть"
else
  echo "generate.sh: генерирую RSA-ключ slink-apk.rsa (4096)"
  openssl genrsa -out "$OUT/slink-apk.rsa" 4096
fi
openssl rsa -in "$OUT/slink-apk.rsa" -pubout -out "$OUT/slink-apk.rsa.pub" 2>/dev/null
openssl rsa -in "$OUT/slink-apk.rsa" -noout -check >/dev/null

# ── публичные ключи в репозиторий ───────────────────────────────────────────

install -m 0644 "$OUT/slink.gpg" "$REL_ROOT/apt/slink.gpg"
install -m 0644 "$OUT/slink.asc.pub" "$REL_ROOT/apt/slink.asc"
install -m 0644 "$OUT/slink-apk.rsa.pub" "$REL_ROOT/apk/slink-apk.rsa.pub"

# ── secrets.env (base64, одна строка) ───────────────────────────────────────

b64() { base64 <"$1" | tr -d '\n'; }
REPO_GPG_KEY_B64="$(b64 "$OUT/slink.asc")"
APK_SIGN_KEY_B64="$(b64 "$OUT/slink-apk.rsa")"

printf '%s' "$REPO_GPG_KEY_B64" | base64 -d | gpg --list-packets >/dev/null 2>&1 ||
  die "REPO_GPG_KEY: base64 не декодируется в GPG-ключ"
[ -s "$OUT/slink-apk.rsa.pub" ] || die "нет публичного ключа apk"

cat >"$OUT/secrets.env" <<EOF
# Gitea Actions → Settings → Secrets. Значения — base64 одной строкой.
REPO_GPG_KEY=$REPO_GPG_KEY_B64
APK_SIGN_KEY=$APK_SIGN_KEY_B64
EOF
chmod 600 "$OUT/secrets.env"

echo
echo "Готово."
echo "  GPG fingerprint: $fpr"
echo "  GPG secret:      $OUT/slink.asc"
echo "  GPG public:      $REL_ROOT/apt/slink.gpg ($REL_ROOT/apt/slink.asc)"
echo "  APK secret:      $OUT/slink-apk.rsa"
echo "  APK public:      $REL_ROOT/apk/slink-apk.rsa.pub"
echo "  Secrets:         $OUT/secrets.env (0600)"
echo
echo "Дальше:"
echo "  1) Gitea → slink/s3proxy → Settings → Actions → Secrets:"
echo "     REPO_GPG_KEY  = $(printf '%s' "$REPO_GPG_KEY_B64" | cut -c1-12)…"
echo "     APK_SIGN_KEY  = $(printf '%s' "$APK_SIGN_KEY_B64" | cut -c1-12)…"
echo "     (полные значения — в secrets.env)"
echo "  2) Сохраните $OUT в защищённом месте: без приватных ключей нельзя"
echo "     подписывать новые релизы, а смена ключей ломает обновления у клиентов."
