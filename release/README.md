# Релизы s3proxy

Релизная обвязка: сборка пакетов, подпись и публикация `apt` / `apk` /
Homebrew-tap в S3 через сервис `repo-pub`, плюс контейнерный образ в Docker Hub.
Никакого `rsync`/`ssh` и Gitea Packages: каждый джоб читает и пишет только S3 по
presigned URL, а `repo-pub` выдаёт планы загрузки, публикует и чистит.

```
prepare
  ├─ build-linux-amd64 ─┐
  ├─ build-linux-arm64 ─┴→ sign-apt ──┐
  ├─ build-darwin-amd64 ┐             │
  ├─ build-darwin-arm64 ┘             │
  ├─ build-apk-x86_64 ──┐             │
  ├─ build-apk-aarch64 ─┴→ sign-apk ──┤
  └─ docker-build ────────────────────┤   (собирает временный CI-тег)
                                      ▼
                                    gate ─┬→ publish-apt ──┐
                                          ├→ publish-apk ──┼→ publish-site
                                          ├→ publish-tap ──┘  (только stable)
                                          └→ publish-docker   (retag → финальные)
prune (schedule / workflow_dispatch)
```

Сборки идут параллельно. `sign-apt`, `sign-apk` и `docker-build` тоже
выполняются до `gate`. `gate` — глобальный шлюз без `if`: если любая сборка,
подпись или `docker-build` упала/пропущена, `gate` пропускается и **ни один
`publish-*` не стартует**. То есть финальные артефакты не публикуются, пока не
пройдено всё предшествующее.

## 0. Матрица артефактов

Один бинарник `s3proxy` (`./cmd/s3proxy`), без GUI и без macOS-нативных
сборок.

| Артефакт | Где собирается | Раннер / образ | Каталог |
|---|---|---|---|
| `.deb` amd64 / arm64 | `build-linux-amd64` / `build-linux-arm64` | `gitea-go` (Go, кросс-компиляция) | apt |
| darwin `tar.gz` amd64/arm64 | `build-darwin-amd64` / `build-darwin-arm64` | `gitea-go` (кросс-компиляция Go, CGO_ENABLED=0) | tap |
| `.apk` x86_64/aarch64 | `build-apk-x86_64` / `build-apk-aarch64` | `gitea-apk` | apk |
| образ `linux/amd64`+`linux/arm64` | `docker-build` (временный тег) → `publish-docker` (retag) | `gitea-buildx` (dind + buildx + qemu) | Docker Hub |

Правило: всё собирается кросс-компиляцией Go `CGO_ENABLED=0` на amd64-хостах.
macOS-раннер не нужен: darwin-архивы — обычная кросс-компиляция на `gitea-go`.
Каждая build-джоба создаёт свой `SHA256SUMS-<artifact>-<arch>` (например
`SHA256SUMS-linux-amd64`, `SHA256SUMS-darwin-arm64`, `SHA256SUMS-apk-x86_64`)
и грузит в staging только свои артефакты — сначала артефакты, затем
контрольную сумму. `sign-apt`/`sign-apk` после `s3.sh fetch staging staging`
проверяют `SHA256SUMS*` (любая присутствующая контрольная сумма уже ссылается
на загруженные файлы; свои — `SHA256SUMS-linux-*` для deb, `SHA256SUMS-apk-*`
для apk — обязательны), затем строят и подписывают индексы. Остальные сборки
идут параллельно, поэтому их файлы в снимке staging могут отсутствовать.

## 1. Раскладка и доступ

Артефакты лежат в S3-бакете публикации, префиксы:

```
staging/s3proxy/<run>/...        сырые артефакты build-джобы (lifecycle 14 дней)
signed/s3proxy/<run>/<repo>/...  подписанные, вход для publish
live/s3proxy/<repo>/...          публичное, иммутабельно
```

`<run>` = `<run_number>-<sha7>`; `<repo>` = `apt` | `apk` | `tap`.

Публичное чтение — по bucket policy только `live/*`, наружу — через домены:

```
https://apt.slink.ws/s3proxy/...
https://apk.slink.ws/s3proxy/...
https://tap.slink.ws/s3proxy/...
```

Базы вынесены в `APT_BASE_URL` / `APK_BASE_URL` / `TAP_BASE_URL`
(`release/settings.env`) и переопределяются одноимёнными переменными.

`repo-pub` (`REPO_PUB_URL`, по умолчанию `https://repo.slink.ws`) принимает
`Authorization: Bearer <token>` и умеет:

| Метод | Роль | Что |
|---|---|---|
| `POST /v1/upload-plan` | build (staging), sign (signed) | presigned PUT |
| `POST /v1/download-plan` | sign, publish | presigned GET |
| `POST /v1/publish` | publish | `signed/<run>/<repo>/*` → `live/s3proxy/<repo>/*`, индексы последними |
| `POST /v1/list` | publish, prune, sign | листинг `live/s3proxy/...` |
| `POST /v1/delete` | prune | удаление версий под `live/s3proxy/...` |

## 2. Каналы и версии

| Канал | Ветки / ref | apt suite | deb | apk | tap | docker |
|---|---|---|---|---|---|---|
| stable | `master`, тег `v*` | `stable` | `X.Y.Z-R` | `X.Y.Z` + `pkgrel=R` | публикуется | `<VERSION>`, `latest` |
| unstable | `master`, `develop`, `feature/*`, `fix/*`, `chore/*`, `refactor/*` | `unstable` | `X.Y.Z~dev-R` | `X.Y.Z` + `pkgrel=R` | не публикуется | `<VERSION>-unstable` |

Guard в `prepare` падает до сборки, если ветка не соответствует каналу.
`VERSION` обязан совпадать с тегом для stable (`v0.1.0` ↔ `0.1.0`); для
unstable версия берётся из `VERSION`.

`R` — максимальная существующая ревизия этой версии + 1. Считается в
`prepare` до сборки: `POST /v1/list` по `live/s3proxy/apt/pool/<suite>/`,
`live/s3proxy/apk/<suite>/` и `live/s3proxy/tap/`, разбор имён
`s3proxy_X.Y.Z-R_*.deb`, `s3proxy-X.Y.Z-rR.apk` и
`s3proxy-X.Y.Z[.R]-darwin-*.tar.gz`. Ревизия общая для всех поддеревьев
(максимум + 1): tap не чистится `prune`, и его имена иммутабельны, иначе
повторный выпуск той же версии упрётся в 409. Вход `rev` переопределяет её для
всех репозиториев.

`~dev` сортируется ниже стабильной версии: stable-хост увидит апгрейд до
stable, а unstable-версию — никогда.

## 3. Файлы

```
release/
  settings.env          адреса, каналы, раскладка (без секретов)
  ci/
    common.sh           версия, канал, run id, maxrev
    s3.sh               curl+jq обёртка repo-pub (plan/upload/fetch/publish/list/delete)
    upload.sh           sha256 + s3.sh upload
    site.sh             рендер версий из индексов + PUT /v1/site
    apt-index.sh        Packages/Release + gpg-подпись → дерево apt/
    apk-index.sh        merge APKINDEX + abuild-sign → дерево apk/
    prune.sh            ротация live по KEEP_CUR_REVS / KEEP_PREV_VERS
    import-secrets.sh   ключи подписи Gitea → FS джобы (--gpg / --apk)
    build-deb.sh        deb (ARCHS, по умолчанию amd64 arm64)
    build-darwin.sh     darwin tar.gz (ARCHS, по умолчанию amd64 arm64)
    build-apk.sh        Alpine .apk (ARCHS, по умолчанию x86_64 aarch64; подпись abuild)
    jq_compat.py        python3-fallback для jq
  apk/APKBUILD          рецепт Alpine
  tap/update-formula.sh формула Homebrew (s3proxy)
  keys/                 генерация ключей подписи (README/generate/to-gitea)
site/                    лендинг s3proxy.slink.ws (index.html, style.css, app.js)
.gitea/workflows/release.yml   основной релизный пайплайн
.gitea/workflows/site.yml      отдельная выкатка сайта (ручной запуск)
```

## 4. Секреты и переменные

Секреты (Gitea → Settings → Secrets):

| Секрет | Для чего |
|---|---|
| `REPO_PUB_TOKEN_BUILD` | presigned PUT в `staging` (build) |
| `REPO_PUB_TOKEN_SIGN` | чтение staging, PUT в `signed` (sign) |
| `REPO_PUB_TOKEN_PUBLISH` | `download-plan`, `publish`, `list` |
| `REPO_PUB_TOKEN_PRUNE` | `list` + `delete` в `live` |
| `REPO_GPG_KEY` | base64 приватного GPG-ключа `slink` (sign-apt) |
| `APK_SIGN_KEY` | base64 приватного RSA для `.apk`/APKINDEX (build-apk и sign-apk) |
| `TAP_GITHUB_TOKEN` | push в GitHub-репозиторий tap |
| `DOCKERHUB_USERNAME` | логин Docker Hub (docker-build, publish-docker) |
| `DOCKERHUB_TOKEN` | пароль/токен Docker Hub (docker-build, publish-docker) |

Переменные (vars), необязательные:

| Переменная | По умолчанию |
|---|---|
| `REPO_PUB_URL` | `https://repo.slink.ws` |
| `APT_BASE_URL` | `https://apt.slink.ws/s3proxy` |
| `APK_BASE_URL` | `https://apk.slink.ws/s3proxy` |
| `TAP_BASE_URL` | `https://tap.slink.ws/s3proxy` |
| `GITHUB_REPO` | `slink-ws/s3proxy` |
| `TAP_REPO_SLUG` | `slink-ws/homebrew-tap` |

Токены и presigned URL передаются `curl` через конфиг на stdin, поэтому не
попадают в argv. Ключи подписи живут в sign-джобах; `APK_SIGN_KEY` также нужен
`build-apk-*`, потому что `abuild` подписывает `.apk` уже на сборке.

## 5. Метки раннеров

```
gitea-go:docker://cr.slink.ws/builder/gitea-go:1
gitea-apk:docker://cr.slink.ws/builder/gitea-apk:1
gitea-buildx:docker://cr.slink.ws/builder/gitea-buildx:1
```

`gitea-buildx` — privileged-джоб с dockerd внутри; под эту метку нужен
отдельный раннер с `container.privileged: true` (см. `common/builder`).
Первый шаг docker-джобов — `buildx-start`.

`prepare`, `build-linux-*`, `build-darwin-*`, `sign-apt`,
`gate`, `publish-apt`, `publish-apk`, `publish-site`, `prune` — `gitea-go`
(нужны `go`, `curl`, `jq`, `apt-get`, `dpkg-deb`);
`build-apk-*`, `sign-apk`, `publish-tap` — `gitea-apk` (Go + abuild);
`docker-build`, `publish-docker` — `gitea-buildx` (dind + buildx + qemu).
macOS-раннер не используется: darwin-архивы кросс-компилируются на `gitea-go`.

`sign-apt` и `sign-apk` привязаны к `environment: signing` — туда кладутся
`REPO_GPG_KEY` / `APK_SIGN_KEY` и `REPO_PUB_TOKEN_SIGN`.

`docker-build` и `publish-docker` идут на `gitea-buildx` — privileged-образе
с dockerd/buildx/qemu. Джоб начинается с `buildx-start`; если контейнер не
privileged, скрипт падает с хвостом `/var/log/dockerd.log`, а `gate`/`publish-*`
не запускаются (см. §10).

## 6. Индексы

Индексы собирает sign-джоба из уже опубликованного live-индекса + новых
артефактов, без кэша архивов:

- **apt** (`apt-index.sh`): раскладка `pool/<suite>/main/<letter>/<pkg>/`;
  старый `dists/<suite>/main/binary-<arch>/Packages` берётся публичным GET
  (404 = пусто), новые записи добавляются через `apt-ftparchive packages`,
  затем `apt-ftparchive release` и подпись `Release.gpg` + `InRelease`.
- **apk** (`apk-index.sh`): старый `APKINDEX.tar.gz` — публичным GET
  (404 = пусто), записи с тем же `pkgver` заменяются, `apk index` поверх
  распакованного индекса + новых `.apk`, подпись `abuild-sign`.

Старые записи индекса, чей артефакт уже удалён `prune` из `live/`, при сборке
отбрасываются: apt — по `Filename` против листинга `live/s3proxy/apt/`, apk — по
имени `s3proxy-<V>.apk` против `live/s3proxy/apk/<suite>/<arch>/`. В `live`
пакет лежит под каноническим именем `<pkg>-<ver>-r<rel>.apk` — именно такой URL
строит `apk`; суффикс арки (`-x86_64`) остаётся только у файлов в `dist`.

`publish` копирует артефакты, затем индексы (`Packages*`, `Release*`,
`APKINDEX*`) последними. Объект, который уже лежит в `live` с теми же байтами,
пропускается — повтор того же `publish` это no-op.

## 6.1 Сайт проекта

После `publish-apt`/`publish-apk` (и `publish-tap` на stable) отдельный джоб
`publish-site` запускает `release/ci/site.sh`. Сайт —
статический `site/index.html`, `site/style.css`, `site/app.js`; они грузятся в
бакет `slink-sites` под ключом `s3proxy/<path>` через `PUT /v1/site`
(роль/токен `publish`). Публично отдаётся на `https://s3proxy.slink.ws/`.

Версии скрипт берёт из публичных индексов, а не из входов workflow:

| Плейсхолдер | Источник |
|---|---|
| `{{STABLE_VERSION}}` | `apt.slink.ws/s3proxy/dists/stable/main/binary-amd64/Packages`, первая `Version:` |
| `{{UNSTABLE_VERSION}}` | то же для `dists/unstable` (например `0.1.0~dev-1`) |
| `{{TAP_VER}}` | `tap.slink.ws/s3proxy/index.json`, самый свежий `s3proxy-*-darwin-arm64.tar.gz`; fallback — env `TAP_VER` |
| `{{UPDATED_AT}}` | `date -u` на момент рендера |

Недоступный индекс оставляет значение пустым (в HTML отображается «—»).
`DRY_RUN=1` печатает версии и целевые URL без запросов; `SITE_DIR`
переопределяет каталог шаблонов (по умолчанию `<repo>/site`).

Сайт можно выкатить отдельно, без релиза: Actions → `site` → **Run workflow**
(`.gitea/workflows/site.yml`). Шаг `publish site` в `release.yml` сохранён —
после релиза сайт обновляется автоматически.

## 7. Запуск

Только вручную: Actions → `release` → **Run workflow**. На push и теги
сборка не запускается — релиз это осознанное действие.

| Вход | Значение |
|---|---|
| `channel` | `unstable` (по умолчанию) или `stable` |
| `ref` | ветка/тег; пусто — ветка, из которой запущен workflow |
| `rev` | переопределить `R` (все репозитории) |
| `publish` | `false` — только сборка, без sign/publish/docker/tap |
| `task` | `release` или `prune` |

Guard канала: `stable` требует `ref` = `master` или тег `vX.Y.Z`
(`VERSION` обязан совпасть с тегом); `unstable` — `master`, `develop`, `feature/*`,
`fix/*`, `chore/*`, `refactor/*`. Несовпадение падает в `prepare`.

`schedule` (еженедельно) выполняет только `prune`.

### Actions из Gitea, не с GitHub

Workflow использует `actions/checkout@v4`, но Gitea должен брать его из
собственного инстанса: `[actions] DEFAULT_ACTIONS_URL = self` в `app.ini`.
Перед первым запуском в Gitea должен быть импортирован `actions/checkout` —
обычным импортом, без режима зеркала, публичный. Ничего с GitHub во время
сборки не скачивается.

Локально (dry-run, без сети):

```bash
export DRY_RUN=1 RUN=42-abc1234
release/ci/s3.sh plan staging dist/s3proxy_0.1.0-1_amd64.deb
release/ci/s3.sh upload staging dist/s3proxy_0.1.0-1_amd64.deb
release/ci/s3.sh publish apt
```

## 8. Приватность и ротация

- `staging/*` истекает по lifecycle (14 дней); `live/*` не трогается.
- `prune` (`KEEP_CUR_REVS=3`, `KEEP_PREV_VERS=2`): текущую версию храним в
  трёх ревизиях, две предыдущие — по одной. Единица ретенции — **ревизия**, а
  не файл: все архитектуры выбранной ревизии сохраняются или удаляются вместе.
  Удаляются только артефакты (`pool/**`, `*.apk`); индексы prune не трогает —
  их пересобирает следующий sign→publish, отбрасывая записи на отсутствующие
  артефакты.
- Откат — повторный `publish` предыдущего подписанного run (если live не
  пересекается) либо `delete` новой версии prune-токеном.

## 9. Проверка установки

```bash
curl -fsS "https://apt.slink.ws/s3proxy/dists/stable/Release" | head
curl -fsS "https://apk.slink.ws/s3proxy/stable/x86_64/APKINDEX.tar.gz" | tar -tzf - | head
```

apt:

```bash
docker run --rm -it ubuntu:24.04 bash
apt-get update && apt-get install -y ca-certificates curl gnupg
install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://apt.slink.ws/s3proxy/slink.gpg \
  > /etc/apt/keyrings/slink.gpg
echo "deb [signed-by=/etc/apt/keyrings/slink.gpg] \
https://apt.slink.ws/s3proxy stable main" \
  > /etc/apt/sources.list.d/s3proxy.list
apt-get update && apt-get install -y s3proxy
```

apk:

```bash
docker run --rm -it alpine:3.22 sh
wget -O /etc/apk/keys/slink-apk.rsa.pub \
  https://apk.slink.ws/s3proxy/slink-apk.rsa.pub
echo "https://apk.slink.ws/s3proxy/stable" >> /etc/apk/repositories
apk update && apk add s3proxy
```

docker:

```bash
docker manifest inspect docker.io/slinkgo/s3proxy:latest
```

## 10. Публикация образа

Образ собирается из `Containerfile` (multi-stage: `golang:1.27.4-alpine` →
`scratch`), всегда мультиарх `linux/amd64,linux/arm64`, в
`docker.io/slinkgo/s3proxy`. Публикация разбита на два шага, чтобы финальные
теги не появлялись до прохождения `gate`:

1. **`docker-build`** (до `gate`) — `docker buildx build --platform
   linux/amd64,linux/arm64 --push` под **временный CI-тег**:
   - stable → `<VERSION>-ci-<RUN>`
   - unstable → `<VERSION>-unstable-ci-<RUN>`
   где `<RUN>` = `<run_number>-<sha7>`.
2. **`publish-docker`** (после `gate`) — `docker buildx imagetools create`
   перетегирует тот же digest в финальные теги:
   - **stable** → `<VERSION>` и `latest`;
   - **unstable** → только `<VERSION>-unstable` (`latest` не перезаписывается),
   затем `docker buildx imagetools inspect` для проверки манифеста.

`docker-build` работает в `gitea-buildx` (dind + buildx + qemu). Джоб
обязан быть privileged; `buildx-start` поднимает dockerd, регистрирует arm64
и создаёт builder `ci`. Без этого `gate` и `publish-*` не запускаются,
финальный образ не обновляется. Ручная пушка (fallback, вне CI):

```bash
podman build -f Containerfile -t docker.io/slinkgo/s3proxy:latest .
podman push docker.io/slinkgo/s3proxy:latest
```

## 11. Известные ограничения

- Всё собирается `CGO_ENABLED=0` кросс-компиляцией; нативного macOS-раннера и
  GUI нет — darwin-архивы кросс-компилируются на `gitea-go`.
- `docker-build` требует privileged-контейнер (`gitea-buildx`): dockerd
  внутри джоба. Без privileged джоб падает (не `SKIP`), финальный
  мультиарх-образ (`gate` и `publish-docker`) не публикуется, но остальные
  apt/apk/tap-артефакты собираются и подписываются.
- `publish-apk` выполняет smoke на `gitea-go` (debian, без `apk`), поэтому
  apk-smoke пропускается с предупреждением (apt-smoke и `gpg --verify` идут
  всегда). Docker-smoke (`imagetools inspect`) — в `publish-docker`.
- Ни один финальный артефакт (apt/apk/tap/docker/сайт) не публикуется, если
  любая сборка, подпись или `docker-build` завершились неуспешно: `gate`
  пропускается по умолчанию, а `publish-site` дополнительно требует успеха
  `publish-apt` и `publish-apk` (и `publish-tap` на stable; на unstable tap
  отсутствует и сайт публикуется без него).
