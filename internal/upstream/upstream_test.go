package upstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

type recorded struct {
	method        string
	path          string
	query         url.Values
	header        http.Header
	body          []byte
	contentLength int64
}

func newBackend(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, func() []recorded) {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []recorded
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, recorded{
			method:        r.Method,
			path:          r.URL.EscapedPath(),
			query:         r.URL.Query(),
			header:        r.Header.Clone(),
			body:          body,
			contentLength: r.ContentLength,
		})
		mu.Unlock()
		if handle != nil {
			handle(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), seen...)
	}
}

func mustNew(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return c
}

func TestDoUnsigned(t *testing.T) {
	t.Parallel()

	srv, seen := newBackend(t, nil)
	endpoint, _ := url.Parse(srv.URL)
	client := mustNew(t, Config{
		Endpoint:    endpoint,
		Region:      "default",
		AccessKey:   "admin-key",
		SecretKey:   "admin-secret",
		PayloadMode: ModeUnsigned,
	})

	resp, err := client.Do(context.Background(), &Request{
		Method:        "PUT",
		Path:          "/media/Снимок экрана.png",
		RawPath:       "/media/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA%20%D1%8D%D0%BA%D1%80%D0%B0%D0%BD%D0%B0.png",
		RawQuery:      "partNumber=2&uploadId=a%2Bb",
		Header:        http.Header{"Content-Type": {"image/png"}},
		Body:          strings.NewReader("hello body"),
		ContentLength: 10,
	})
	if err != nil {
		t.Fatalf("Do(): %v", err)
	}
	defer resp.Body.Close()

	requests := seen()
	if len(requests) != 1 {
		t.Fatalf("backend requests = %d", len(requests))
	}
	got := requests[0]
	if got.method != "PUT" {
		t.Errorf("method = %q", got.method)
	}
	if want := "/media/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA%20%D1%8D%D0%BA%D1%80%D0%B0%D0%BD%D0%B0.png"; got.path != want {
		t.Errorf("path = %q, want %q", got.path, want)
	}
	if got.query.Get("partNumber") != "2" || got.query.Get("uploadId") != "a+b" {
		t.Errorf("query = %v", got.query)
	}
	if string(got.body) != "hello body" {
		t.Errorf("body = %q", got.body)
	}
	if got.contentLength != 10 {
		t.Errorf("Content-Length = %d", got.contentLength)
	}
	if hash := got.header.Get("x-amz-content-sha256"); hash != "UNSIGNED-PAYLOAD" {
		t.Errorf("x-amz-content-sha256 = %q", hash)
	}
	if auth := got.header.Get("Authorization"); !strings.Contains(auth, "Credential=admin-key/") {
		t.Errorf("Authorization = %q", auth)
	}
	if got.header.Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q", got.header.Get("Content-Type"))
	}
}

func TestDoHashMode(t *testing.T) {
	t.Parallel()

	srv, seen := newBackend(t, nil)
	endpoint, _ := url.Parse(srv.URL)
	tempDir := t.TempDir()
	client := mustNew(t, Config{
		Endpoint:    endpoint,
		Region:      "default",
		AccessKey:   "admin-key",
		SecretKey:   "admin-secret",
		PayloadMode: ModeHash,
		TempDir:     tempDir,
	})

	payload := []byte("hashed payload")
	resp, err := client.Do(context.Background(), &Request{
		Method:        "PUT",
		Path:          "/bucket/key",
		RawPath:       "/bucket/key",
		Header:        make(http.Header),
		Body:          bytes.NewReader(payload),
		ContentLength: int64(len(payload)),
	})
	if err != nil {
		t.Fatalf("Do(): %v", err)
	}
	defer resp.Body.Close()

	got := seen()[0]
	if !bytes.Equal(got.body, payload) {
		t.Errorf("body = %q", got.body)
	}
	if got.contentLength != int64(len(payload)) {
		t.Errorf("Content-Length = %d", got.contentLength)
	}
	sum := sha256.Sum256(payload)
	if hash := got.header.Get("x-amz-content-sha256"); hash != hex.EncodeToString(sum[:]) {
		t.Errorf("x-amz-content-sha256 = %q, want the payload hash", hash)
	}

	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool file left behind: %v", entries)
	}
}

func TestDoHashModeEmptyBody(t *testing.T) {
	t.Parallel()

	srv, seen := newBackend(t, nil)
	endpoint, _ := url.Parse(srv.URL)
	client := mustNew(t, Config{
		Endpoint:    endpoint,
		Region:      "default",
		AccessKey:   "admin-key",
		SecretKey:   "admin-secret",
		PayloadMode: ModeHash,
	})

	resp, err := client.Do(context.Background(), &Request{
		Method:  "GET",
		Path:    "/bucket/key",
		RawPath: "/bucket/key",
		Header:  make(http.Header),
	})
	if err != nil {
		t.Fatalf("Do(): %v", err)
	}
	defer resp.Body.Close()

	if hash := seen()[0].header.Get("x-amz-content-sha256"); hash != emptyPayloadHash {
		t.Errorf("x-amz-content-sha256 = %q, want the empty hash", hash)
	}
}

func TestNoRedirect(t *testing.T) {
	t.Parallel()

	srv, _ := newBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	endpoint, _ := url.Parse(srv.URL)
	client := mustNew(t, Config{
		Endpoint:    endpoint,
		Region:      "default",
		AccessKey:   "admin-key",
		SecretKey:   "admin-secret",
		PayloadMode: ModeUnsigned,
	})

	resp, err := client.Do(context.Background(), &Request{
		Method:  "GET",
		Path:    "/bucket/key",
		RawPath: "/bucket/key",
	})
	if err != nil {
		t.Fatalf("Do(): %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want 307", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/elsewhere" {
		t.Errorf("Location = %q", got)
	}
}

func TestNewValidation(t *testing.T) {
	t.Parallel()

	endpoint, _ := url.Parse("https://s3.example.com")
	tests := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{name: "ok", cfg: Config{Endpoint: endpoint, Region: "default", AccessKey: "a", SecretKey: "s"}},
		{name: "missing endpoint", cfg: Config{Region: "default", AccessKey: "a", SecretKey: "s"}, wantErr: true},
		{name: "bad scheme", cfg: Config{Endpoint: &url.URL{Scheme: "ftp", Host: "x"}, Region: "default", AccessKey: "a", SecretKey: "s"}, wantErr: true},
		{name: "missing region", cfg: Config{Endpoint: endpoint, AccessKey: "a", SecretKey: "s"}, wantErr: true},
		{name: "missing credentials", cfg: Config{Endpoint: endpoint, Region: "default"}, wantErr: true},
		{name: "unknown mode", cfg: Config{Endpoint: endpoint, Region: "default", AccessKey: "a", SecretKey: "s", PayloadMode: "magic"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := New(tt.cfg)
			if tt.wantErr && err == nil {
				t.Fatal("New() = nil, want error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("New() = %v", err)
			}
		})
	}
}
