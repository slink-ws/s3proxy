#!/usr/bin/env bash
# release/ci/apt-index.sh <suite> <debdir> [outdir]
#
# Собирает apt-репозиторий в outdir/apt для загрузки в signed:
#   apt/pool/<suite>/main/<letter>/<pkg>/<pkg>_<ver>-<rev>_<arch>.deb
#   apt/dists/<suite>/main/binary-<arch>/Packages[.gz]
#   apt/dists/<suite>/Release, Release.gpg, InRelease
#   apt/slink.gpg
#
# Старые записи Packages берутся из публичного live-индекса
# ($APT_BASE_URL/dists/<suite>/main/binary-<arch>/Packages); 404 = пусто.
# Подпись — GPG_KEY_ID (ключ импортирует import-secrets.sh --gpg).
set -euo pipefail
# shellcheck source=common.sh
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"
need_cmd apt-ftparchive
need_cmd gpg
need_cmd curl
need_cmd dpkg-deb

SUITE="${1:?usage: apt-index.sh <suite> <debdir> [outdir]}"
DEBDIR="${2:?usage: apt-index.sh <suite> <debdir> [outdir]}"
OUTDIR="${3:-${APT_OUT:-$PWD/out}}"
ARCHES="${APT_ARCHES:-amd64 arm64}"
COMPONENT="${COMPONENT:-main}"

# shellcheck disable=SC2153
case " $SUITES " in *" $SUITE "*) ;; *) echo "SUITE=$SUITE не входит в SUITES='$SUITES'" >&2; exit 1 ;; esac
[ -d "$DEBDIR" ] || { echo "нет каталога с deb: $DEBDIR" >&2; exit 1; }

APT="$OUTDIR/apt"
POOL="$APT/pool/$SUITE/$COMPONENT"
DISTS="$APT/dists/$SUITE"
rm -rf "$APT"
mkdir -p "$POOL" "$DISTS"

# 1. Разложить новые .deb по pool/.
count=0
while IFS= read -r -d '' deb; do
  pkg="$(dpkg-deb -f "$deb" Package)"
  [ -n "$pkg" ] || { echo "не удалось прочитать Package из $deb" >&2; exit 1; }
  letter="${pkg:0:1}"
  install -d "$POOL/$letter/$pkg"
  install -m 0644 "$deb" "$POOL/$letter/$pkg/$(basename "$deb")"
  count=$((count + 1))
done < <(find "$DEBDIR" -type f -name '*.deb' -print0)
[ "$count" -gt 0 ] || { echo "в $DEBDIR нет .deb" >&2; exit 1; }
echo "apt-index: $count deb в pool/$SUITE"

# 2. Все stanza из новых deb (Filename относительно корня apt/).
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
( cd "$APT" && apt-ftparchive packages "pool/$SUITE/$COMPONENT" ) > "$WORK/all.packages"

filter_arch() { # <arch> : stdin -> stanzas arch|all
  awk -v arch="$1" '
    function arch_of(rec,   n, i, lines) {
      n = split(rec, lines, "\n")
      for (i = 1; i <= n; i++)
        if (index(lines[i], "Architecture: ") == 1) return substr(lines[i], 15)
      return ""
    }
    BEGIN { RS = ""; ORS = "\n\n" }
    { a = arch_of($0); if (a == arch || a == "all") print }
  '
}

# merge_packages <existing> <new> <out> [filter] [allowlist]
# filter=1 — из существующего индекса отбрасывать stanza, чей Filename
# отсутствует в allowlist (файл удалён prune-ом). Новые записи не фильтруются.
merge_packages() {
  awk -v filter="${4:-0}" -v allowfile="${5:-}" '
    function field(rec, name,   n, i, lines) {
      n = split(rec, lines, "\n")
      for (i = 1; i <= n; i++)
        if (index(lines[i], name ": ") == 1) return substr(lines[i], length(name) + 3)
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
    FILENAME == ARGV[1] {
      fn = field($0, "Filename")
      if (filter == 1 && !(fn in allowed)) next
      k = field($0, "Package") "|" field($0, "Version") "|" field($0, "Architecture")
      nk[k] = 1
      nf[fn] = 1
      new[++c] = $0
      next
    }
    {
      k = field($0, "Package") "|" field($0, "Version") "|" field($0, "Architecture")
      if (k in nk) next
      if (field($0, "Filename") in nf) next
      old[++o] = $0
    }
    END {
      for (i = 1; i <= o; i++) print old[i]
      for (i = 1; i <= c; i++) print new[i]
    }
  ' "$1" "$2" > "$3"
}

# 3. Список текущих live-файлов apt: по нему отбрасываем записи индекса на
# артефакты, удалённые prune-ом. list — роль sign (ключи live/<p>/apt/pool/...).
# Если list недоступен — предупреждаем и сохраняем прежнее поведение.
LIVE_FILTER=0
LIVE_ALLOW="$WORK/live-apt.rel"
: > "$LIVE_ALLOW"
if "$CI_DIR"/s3.sh list "live/$PROJECT/apt/" sign > "$WORK/live-apt.keys" 2>"$WORK/live-apt.err"; then
  sed "s#^live/$PROJECT/apt/##" "$WORK/live-apt.keys" | grep -v '^$' > "$LIVE_ALLOW" || true
  LIVE_FILTER=1
else
  echo "apt-index: не удалось получить live-список (фильтр удалённых записей выключен): $(cat "$WORK/live-apt.err" 2>/dev/null)" >&2
fi

# 4. Packages на каждый arch: существующий live-индекс + новые записи.
for arch in $ARCHES; do
  outdir="$DISTS/main/binary-$arch"
  mkdir -p "$outdir"
  existing="$WORK/existing-$arch.packages"
  url="$APT_BASE_URL/dists/$SUITE/main/binary-$arch/Packages"
  if ! curl -fsS -m 60 -o "$existing" "$url"; then
    : > "$existing"
    echo "apt-index: $arch — существующий Packages не найден (404/ошибка), начинаю с пустого"
  fi
  filter_arch "$arch" < "$WORK/all.packages" > "$WORK/new-$arch.packages"
  merge_packages "$existing" "$WORK/new-$arch.packages" "$outdir/Packages" "$LIVE_FILTER" "$LIVE_ALLOW"
  gzip -9n -c "$outdir/Packages" > "$outdir/Packages.gz"
done

# 5. Release: apt-ftparchive считает размеры и хэши Packages[.gz].
( cd "$DISTS" && apt-ftparchive \
    -o APT::FTPArchive::Release::Origin="$PROJECT" \
    -o APT::FTPArchive::Release::Label="$PROJECT" \
    -o APT::FTPArchive::Release::Suite="$SUITE" \
    -o APT::FTPArchive::Release::Codename="$SUITE" \
    -o APT::FTPArchive::Release::Architectures="$ARCHES" \
    -o APT::FTPArchive::Release::Components="$COMPONENT" \
    -o APT::FTPArchive::Release::Description="$PROJECT package repository" \
    release . > Release.tmp )
mv "$DISTS/Release.tmp" "$DISTS/Release"

# 6. Подпись Release.gpg (detached armor) и InRelease (clearsign).
gpg --batch --yes --armor --detach-sign -u "$GPG_KEY_ID" \
  -o "$DISTS/Release.gpg" "$DISTS/Release"
gpg --batch --yes --clearsign -u "$GPG_KEY_ID" \
  -o "$DISTS/InRelease" "$DISTS/Release"

# 7. Публичный ключ для клиентов.
gpg --batch --export "$GPG_KEY_ID" > "$APT/$GPG_KEY_ID.gpg" 2>/dev/null
[ -s "$APT/$GPG_KEY_ID.gpg" ] || { echo "нет публичного ключа $GPG_KEY_ID" >&2; exit 1; }

gpg --verify "$DISTS/Release.gpg" "$DISTS/Release" >/dev/null 2>&1 \
  || { echo "подпись Release.gpg не сходится" >&2; exit 1; }
echo "apt-index: готово $SUITE ($ARCHES) -> $APT"
