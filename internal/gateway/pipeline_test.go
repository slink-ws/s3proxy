package gateway_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"slink.ws/s3proxy/internal/accesslog"
	"slink.ws/s3proxy/internal/auth"
	"slink.ws/s3proxy/internal/config"
	"slink.ws/s3proxy/internal/gateway"
	"slink.ws/s3proxy/internal/testsign"
	"slink.ws/s3proxy/internal/upstream"
)

// TestPipelineEndToEnd wires config, auth, chunked decoding, upstream signing
// and gateway behind a real HTTP server and uploads a streaming body.
func TestPipelineEndToEnd(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte("Mattermost attachment "), 20_000) // ~400 KiB

	be := &backend{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"5d41402abc4b2a76b9719d911017c592"`)
		w.WriteHeader(http.StatusOK)
	}}
	backendSrv := httptest.NewServer(be)
	defer backendSrv.Close()

	env := map[string]string{
		"PROXY_BUCKET":            testBucket,
		"PROXY_ENDPOINT":          backendSrv.URL,
		"PROXY_REGION":            testRegion,
		"PROXY_ACCESS_KEY":        "admin-key",
		"PROXY_SECRET_KEY":        "admin-secret",
		"PROXY_CLIENT_ACCESS_KEY": testAccessKey,
		"PROXY_CLIENT_SECRET_KEY": testSecretKey,
		// The test backend speaks plain HTTP, so the outgoing payload is hashed.
		"PROXY_PAYLOAD_MODE":  "hash",
		"PROXY_MAX_OBJECT_MB": "64",
	}
	cfg, err := config.Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	up, err := upstream.New(upstream.Config{
		Endpoint:    cfg.Endpoint,
		Region:      cfg.Region,
		AccessKey:   cfg.AccessKey,
		SecretKey:   cfg.SecretKey,
		PayloadMode: string(cfg.PayloadMode),
	})
	if err != nil {
		t.Fatalf("upstream.New: %v", err)
	}
	handler, err := gateway.New(gateway.Config{
		Bucket:    cfg.Bucket,
		MaxBytes:  cfg.MaxObjectBytes,
		Verifier:  auth.New(auth.Config{AccessKey: cfg.ClientAccessKey, SecretKey: cfg.ClientSecretKey, Region: cfg.Region}),
		Upstream:  up,
		AccessLog: accesslog.New(io.Discard),
	})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	frontend := httptest.NewServer(handler)
	defer frontend.Close()

	target, err := url.Parse(frontend.URL + "/" + testBucket + "/2026/07/22/file.bin")
	if err != nil {
		t.Fatal(err)
	}
	req := &http.Request{
		Method: "PUT",
		URL:    target,
		Host:   target.Host,
		Header: make(http.Header),
	}
	req.Header.Set("Content-Encoding", "aws-chunked")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("x-amz-content-sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
	req.Header.Set("x-amz-decoded-content-length", strconv.Itoa(len(payload)))
	signed := testsign.Sign(req, testCreds, time.Now())
	body := testsign.EncodeChunked(payload, signed, nil)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT through the pipeline: %v", err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("ETag"); got != `"5d41402abc4b2a76b9719d911017c592"` {
		t.Errorf("ETag = %q", got)
	}

	requests := be.requests()
	if len(requests) != 1 {
		t.Fatalf("backend requests = %d", len(requests))
	}
	got := requests[0]
	if !bytes.Equal(got.body, payload) {
		t.Fatalf("backend body = %d bytes, want %d", len(got.body), len(payload))
	}
	if got.contentLength != int64(len(payload)) {
		t.Errorf("Content-Length = %d, want %d", got.contentLength, len(payload))
	}
	sum := sha256.Sum256(payload)
	if hash := got.header.Get("x-amz-content-sha256"); hash != hex.EncodeToString(sum[:]) {
		t.Errorf("x-amz-content-sha256 = %q, want the payload sha256", hash)
	}
}
