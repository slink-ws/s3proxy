# Build the static s3proxy binary and ship it on scratch.
# Build context: this repository root.
#   podman build -f Containerfile \
#     -t docker.io/slinkgo/s3proxy:latest .
#
# The build stage always runs on the builder's native platform and
# cross-compiles for TARGETOS/TARGETARCH. That makes multiarch builds work
# without qemu/binfmt emulation.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.4-alpine AS build

ARG TARGETOS
ARG TARGETARCH

RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eux; \
    goos="${TARGETOS:-$(go env GOOS)}"; \
    goarch="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -ldflags='-s -w' -o /out/s3proxy ./cmd/s3proxy

FROM scratch

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/s3proxy /s3proxy

USER 65534:65534
EXPOSE 9000
ENTRYPOINT ["/s3proxy"]
