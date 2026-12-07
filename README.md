# s3proxy

Authenticating S3 gateway for Mattermost media. One process per instance and
one bucket per process: Mattermost signs requests with its own gateway key,
`s3proxy` verifies the SigV4 header and the `aws-chunked` chunk signatures,
then signs the request to the backend S3 with the provider key and streams the
body through without buffering it in memory.

```
Mattermost (minio-go) ──HTTP──▶ s3proxy :9000 ──HTTPS SigV4──▶ S3/RGW
```

The gateway is meant for Mattermost's S3 file store: Mattermost keeps the
gateway key, while the backend provider key never leaves the proxy. It works
with any S3-compatible backend, including Ceph RGW and MinIO.

## Build and test

```bash
go vet ./...
go test ./... -race -count=1
CGO_ENABLED=0 go build -trimpath -o s3proxy ./cmd/s3proxy
CGO_ENABLED=0 go build -trimpath -o s3probe ./cmd/s3probe
```

`s3probe` is a small minio-go client used for smoke tests: `put`, `get`
(with `-range`), `list`, `copy`, `remove`, `bucket-exists`.

## Configuration

Environment only, secrets are never logged:

| Variable | Default | Purpose |
|---|---|---|
| `PROXY_LISTEN` | `:9000` | listen address |
| `PROXY_BUCKET` | — | the only allowed bucket |
| `PROXY_ENDPOINT` | — | backend S3 URL (TLS required for `unsigned`) |
| `PROXY_REGION` | `default` | signing region |
| `PROXY_ACCESS_KEY` / `PROXY_SECRET_KEY` | — | backend credentials |
| `PROXY_CLIENT_ACCESS_KEY` / `PROXY_CLIENT_SECRET_KEY` | — | key Mattermost signs with |
| `PROXY_PAYLOAD_MODE` | `unsigned` | `unsigned` (`UNSIGNED-PAYLOAD`) or `hash` (spool + sha256) |
| `PROXY_MAX_OBJECT_MB` | `128` | decoded body limit |
| `PROXY_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

`GET /healthz` returns `ok` without touching the backend. Every request writes
one JSON line to stderr: time, method, bucket, key, status, bytes in/out,
duration, remote address.

## Install

Prebuilt packages are published to a public apt/apk repository, a Homebrew tap
and Docker Hub. Addresses live in `release/settings.env`.

### Docker

```bash
docker run -d --name s3proxy -p 9000:9000 \
  -e PROXY_BUCKET=mattermost \
  -e PROXY_ENDPOINT=https://s3.example.com \
  -e PROXY_REGION=default \
  -e PROXY_ACCESS_KEY=backend-key \
  -e PROXY_SECRET_KEY=backend-secret \
  -e PROXY_CLIENT_ACCESS_KEY=gateway-key \
  -e PROXY_CLIENT_SECRET_KEY=gateway-secret \
  docker.io/slinkgo/s3proxy:latest
```

The image is `linux/amd64` (and `linux/arm64` when the CI runner has
buildx+qemu), built from `Containerfile` on `scratch` with CA certificates.

### Debian/Ubuntu (apt)

```bash
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://apt.slink.ws/s3proxy/slink.gpg |
  sudo tee /etc/apt/keyrings/slink.gpg >/dev/null
echo "deb [signed-by=/etc/apt/keyrings/slink.gpg] https://apt.slink.ws/s3proxy stable main" |
  sudo tee /etc/apt/sources.list.d/s3proxy.list
sudo apt update
sudo apt install s3proxy
```

### Alpine (apk)

```bash
wget -O /etc/apk/keys/slink-apk.rsa.pub https://apk.slink.ws/s3proxy/slink-apk.rsa.pub
echo "https://apk.slink.ws/s3proxy/stable" >> /etc/apk/repositories
apk update
apk add s3proxy
```

### macOS (Homebrew)

```bash
brew tap slink-ws/tap
brew install s3proxy
```

## Image

Published as `docker.io/slinkgo/s3proxy`. CI builds and pushes it on release;
`stable` publishes `<VERSION>` and `latest`, `unstable` publishes only
`<VERSION>-unstable`. For an arm64 image the runner needs `buildx` and qemu;
without them the image is amd64-only (stated above).

Manual build as a fallback (outside CI):

```bash
podman build -f Containerfile -t docker.io/slinkgo/s3proxy:latest .
podman push docker.io/slinkgo/s3proxy:latest
```

## Releases

Packaging, signing and publishing are wired in `release/` and
`.gitea/workflows/release.yml`, modelled on the 2fa pipeline. Everything is
built with `CGO_ENABLED=0` cross-compilation; there is no GUI and no native
macOS runner.

```
release/
  settings.env          addresses, channels, layout (no secrets)
  ci/                   build-deb/build-darwin/build-apk, apt/apk indexes,
                        s3.sh (repo-pub client), upload/site/prune, import-secrets
  apk/APKBUILD          Alpine recipe
  tap/update-formula.sh Homebrew formula (s3proxy)
  keys/                 signing-key generation (README/generate/to-gitea)
site/                   landing page (s3proxy.slink.ws)
.gitea/workflows/release.yml   release pipeline (manual + weekly prune)
.gitea/workflows/site.yml      standalone site deploy (manual)
```

Artifacts:

| Artifact | Job | Runner | Repo |
|---|---|---|---|
| `.deb` amd64/arm64 | `build` | `gitea-go` | apt |
| darwin `tar.gz` amd64/arm64 | `build` | `gitea-go` | tap |
| `.apk` x86_64/aarch64 | `build-apk` | `gitea-apk` | apk |
| container image | `docker` | `gitea-go` | Docker Hub |

Channels: `stable` (`master` or tag `vX.Y.Z`) publishes to `stable` suites and
Docker Hub `<VERSION>`+`latest`; `unstable` (`develop`, `feature/*`, `fix/*`,
`chore/*`, `refactor/*`) publishes to `unstable` and only `<VERSION>-unstable`
(the tap and `latest` are not touched). See `release/README.md` for the full
layout, retention policy and index building.

### Gitea secrets

Repository `slink/s3proxy` → Settings → Actions → Secrets:

| Secret | Purpose |
|---|---|
| `REPO_PUB_TOKEN_BUILD` | presigned PUT to `staging` |
| `REPO_PUB_TOKEN_SIGN` | read staging, PUT to `signed` |
| `REPO_PUB_TOKEN_PUBLISH` | `download-plan`, `publish`, `list`, site |
| `REPO_PUB_TOKEN_PRUNE` | `list` + `delete` in `live` |
| `REPO_GPG_KEY` | base64 private GPG key `slink` (apt signing) |
| `APK_SIGN_KEY` | base64 private RSA key (`.apk`/APKINDEX signing) |
| `TAP_GITHUB_TOKEN` | push the Homebrew formula |
| `DOCKERHUB_USERNAME` | Docker Hub login |
| `DOCKERHUB_TOKEN` | Docker Hub token/password |

Optional vars: `REPO_PUB_URL`, `APT_BASE_URL`, `APK_BASE_URL`, `TAP_BASE_URL`, `GITHUB_REPO`,
`TAP_REPO_SLUG`. No private keys live in git; only the `keys/` scripts and
`README` are committed.

### GitHub mirror

The canonical repo is Gitea (`git.slink.ws/slink/s3proxy`). It is mirrored to
GitHub (`github.com/slink-ws/s3proxy`) as a public read-only copy. The release
pipeline runs on Gitea; only the Homebrew formula is pushed to the tap repo.
