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

## Image

Published as `docker.io/slinkgo/s3proxy`:

```bash
podman build -f Containerfile -t docker.io/slinkgo/s3proxy:latest .
podman push docker.io/slinkgo/s3proxy:latest
```
