#!/usr/bin/env bash
# release/ci/import-secrets.sh [--gpg] [--apk] — развернуть ключи подписи
# Gitea Actions в файловой системе джобы. SSH/Gitea Packages не нужны.
#
# Секреты хранятся в Gitea одной base64-строкой (многострочные значения
# искажаются при передаче через env):
#   REPO_GPG_KEY   — приватный GPG-ключ подписи apt (UID slink);
#   APK_SIGN_KEY   — приватный RSA-ключ подписи .apk/APKINDEX.
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

GPG=0
APK=0
[ $# -eq 0 ] && { sed -n '2,/^set -euo/p' "$0" | sed -n 's/^# //p'; exit 1; }
while [ $# -gt 0 ]; do
  case "$1" in
    --gpg) GPG=1 ;;
    --apk) APK=1 ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed -n 's/^# //p'; exit 0 ;;
    *) echo "usage: $0 [--gpg] [--apk]" >&2; exit 1 ;;
  esac
  shift
done

if [ "$GPG" = 1 ]; then
  [ -n "${REPO_GPG_KEY:-}" ] || { echo "нет REPO_GPG_KEY (base64)" >&2; exit 1; }
  printf '%s' "$REPO_GPG_KEY" | base64 -d | gpg --batch --import
  mkdir -p "$REL_ROOT/apt"
  gpg --batch --export "$GPG_KEY_ID" > "$REL_ROOT/apt/$GPG_KEY_ID.gpg"
  gpg --list-secret-keys "$GPG_KEY_ID"
  echo "gpg key: $GPG_KEY_ID -> $REL_ROOT/apt/$GPG_KEY_ID.gpg"
fi

if [ "$APK" = 1 ]; then
  [ -n "${APK_SIGN_KEY:-}" ] || { echo "нет APK_SIGN_KEY (base64)" >&2; exit 1; }
  mkdir -p "$HOME/.abuild" "$REL_ROOT/apk"
  printf '%s' "$APK_SIGN_KEY" | base64 -d > "$HOME/.abuild/$APK_KEY_NAME"
  chmod 600 "$HOME/.abuild/$APK_KEY_NAME"
  openssl rsa -in "$HOME/.abuild/$APK_KEY_NAME" -pubout \
    > "$HOME/.abuild/$APK_KEY_NAME.pub" 2>/dev/null
  cp "$HOME/.abuild/$APK_KEY_NAME.pub" "$REL_ROOT/apk/$APK_KEY_NAME.pub"
  echo "apk key: $HOME/.abuild/$APK_KEY_NAME"
fi
