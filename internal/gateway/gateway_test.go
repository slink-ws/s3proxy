package gateway_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"slink.ws/s3proxy/internal/accesslog"
	"slink.ws/s3proxy/internal/auth"
	"slink.ws/s3proxy/internal/gateway"
	"slink.ws/s3proxy/internal/testsign"
	"slink.ws/s3proxy/internal/upstream"
)

const (
	testBucket    = "media"
	testAccessKey = "gateway-client"
	testSecretKey = "gateway-secret"
	testRegion    = "default"
)

var testCreds = testsign.Credentials{AccessKey: testAccessKey, SecretKey: testSecretKey, Region: testRegion}

type backendRequest struct {
	method        string
	path          string
	query         url.Values
	header        http.Header
	body          []byte
	contentLength int64
}

type backend struct {
	mu     sync.Mutex
	got    []backendRequest
	handle func(w http.ResponseWriter, r *http.Request)
}

func (b *backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.got = append(b.got, backendRequest{
		method:        r.Method,
		path:          r.URL.EscapedPath(),
		query:         r.URL.Query(),
		header:        r.Header.Clone(),
		body:          body,
		contentLength: r.ContentLength,
	})
	b.mu.Unlock()
	if b.handle != nil {
		b.handle(w, r)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (b *backend) requests() []backendRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]backendRequest(nil), b.got...)
}

func newGateway(t *testing.T, backendURL string, maxBytes int64) (*gateway.Handler, *bytes.Buffer) {
	t.Helper()
	endpoint, err := url.Parse(backendURL)
	if err != nil {
		t.Fatalf("parse backend url: %v", err)
	}
	up, err := upstream.New(upstream.Config{
		Endpoint:    endpoint,
		Region:      testRegion,
		AccessKey:   "admin-key",
		SecretKey:   "admin-secret",
		PayloadMode: upstream.ModeUnsigned,
	})
	if err != nil {
		t.Fatalf("upstream.New: %v", err)
	}
	logs := &bytes.Buffer{}
	h, err := gateway.New(gateway.Config{
		Bucket:    testBucket,
		MaxBytes:  maxBytes,
		Verifier:  auth.New(auth.Config{AccessKey: testAccessKey, SecretKey: testSecretKey, Region: testRegion}),
		Upstream:  up,
		AccessLog: accesslog.New(logs),
	})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	return h, logs
}

func signedRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("x-amz-content-sha256", auth.EmptyPayloadHash)
	testsign.Sign(r, testCreds, time.Now())
	return r
}

func streamingRequest(t *testing.T, method, target string, payload []byte, trailer http.Header) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	hash := "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	if trailer != nil {
		hash += "-TRAILER"
	}
	r.Header.Set("Content-Encoding", "aws-chunked")
	r.Header.Set("x-amz-content-sha256", hash)
	r.Header.Set("x-amz-decoded-content-length", strconv.Itoa(len(payload)))
	signed := testsign.Sign(r, testCreds, time.Now())
	body := testsign.EncodeChunked(payload, signed, trailer)
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestHealthz(t *testing.T) {
	t.Parallel()

	be := &backend{}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	rec := serve(h, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	if len(be.requests()) != 0 {
		t.Fatal("healthz reached the backend")
	}
}

func TestRejects(t *testing.T) {
	t.Parallel()

	limit := int64(1 << 20)

	tests := []struct {
		name     string
		build    func(t *testing.T) *http.Request
		wantCode int
		wantXML  string
	}{
		{
			name: "foreign bucket",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "GET", "/slink-backup/key")
			},
			wantCode: http.StatusForbidden,
			wantXML:  "<Code>AccessDenied</Code>",
		},
		{
			name: "root path",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "GET", "/")
			},
			wantCode: http.StatusForbidden,
			wantXML:  "<Code>AccessDenied</Code>",
		},
		{
			name: "empty object key",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "PUT", "/media/")
			},
			wantCode: http.StatusBadRequest,
			wantXML:  "<Code>InvalidRequest</Code>",
		},
		{
			name: "unsupported method",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "PATCH", "/media/key")
			},
			wantCode: http.StatusMethodNotAllowed,
			wantXML:  "<Code>MethodNotAllowed</Code>",
		},
		{
			name: "unsigned request",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return httptest.NewRequest("GET", "/media/key", nil)
			},
			wantCode: http.StatusForbidden,
			wantXML:  "<Code>AccessDenied</Code>",
		},
		{
			name: "body above limit",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := httptest.NewRequest("PUT", "/media/key", nil)
				r.Header.Set("x-amz-content-sha256", auth.EmptyPayloadHash)
				r.Header.Set("x-amz-decoded-content-length", strconv.FormatInt(limit+1, 10))
				testsign.Sign(r, testCreds, time.Now())
				return r
			},
			wantCode: http.StatusRequestEntityTooLarge,
			wantXML:  "<Code>EntityTooLarge</Code>",
		},
		{
			name: "copy source in another bucket",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := httptest.NewRequest("PUT", "/media/key", nil)
				r.Header.Set("x-amz-content-sha256", auth.EmptyPayloadHash)
				r.Header.Set("x-amz-copy-source", "/slink-backup/secret")
				testsign.Sign(r, testCreds, time.Now())
				return r
			},
			wantCode: http.StatusForbidden,
			wantXML:  "<Code>AccessDenied</Code>",
		},
		{
			name: "double slash",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "GET", "/media//key")
			},
			wantCode: http.StatusBadRequest,
			wantXML:  "<Code>InvalidRequest</Code>",
		},
		{
			name: "dot dot segment",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "GET", "/media/a/../b")
			},
			wantCode: http.StatusBadRequest,
			wantXML:  "<Code>InvalidRequest</Code>",
		},
		{
			name: "bad chunk signature",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := streamingRequest(t, "PUT", "/media/key", []byte("payload bytes"), nil)
				body, _ := io.ReadAll(r.Body)
				if i := bytes.Index(body, []byte("payload")); i >= 0 {
					body[i] ^= 0xff
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				return r
			},
			wantCode: http.StatusForbidden,
			wantXML:  "<Code>SignatureDoesNotMatch</Code>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			be := &backend{}
			srv := httptest.NewServer(be)
			defer srv.Close()
			h, _ := newGateway(t, srv.URL, limit)

			rec := serve(h, tt.build(t))
			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.wantCode, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantXML) {
				t.Fatalf("body = %s, want %s", rec.Body.String(), tt.wantXML)
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/xml") {
				t.Errorf("Content-Type = %q", got)
			}
			for _, req := range be.requests() {
				if len(req.body) != 0 {
					t.Fatalf("rejected request forwarded %d body bytes", len(req.body))
				}
			}
		})
	}
}

func TestStreamingPut(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte("0123456789abcdef"), 10_000) // 160 KiB, 3 chunks
	be := &backend{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
		w.Header().Set("x-amz-request-id", "req-1")
		w.WriteHeader(http.StatusOK)
	}}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, logs := newGateway(t, srv.URL, 64<<20)

	r := streamingRequest(t, "PUT", "/media/2026/07/22/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA.png", payload, nil)
	r.Header.Set("Content-Type", "image/png")
	r.Header.Set("x-amz-meta-user", "42")
	r.Header.Set("x-amz-storage-class", "STANDARD")
	rec := serve(h, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"d41d8cd98f00b204e9800998ecf8427e"` {
		t.Errorf("ETag = %q", got)
	}

	requests := be.requests()
	if len(requests) != 1 {
		t.Fatalf("backend requests = %d, want 1", len(requests))
	}
	got := requests[0]
	if got.method != "PUT" {
		t.Errorf("method = %q", got.method)
	}
	if want := "/media/2026/07/22/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA.png"; got.path != want {
		t.Errorf("path = %q, want %q", got.path, want)
	}
	if !bytes.Equal(got.body, payload) {
		t.Errorf("backend body = %d bytes, want %d", len(got.body), len(payload))
	}
	if got.contentLength != int64(len(payload)) {
		t.Errorf("Content-Length = %d, want %d", got.contentLength, len(payload))
	}
	if got.header.Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q", got.header.Get("Content-Type"))
	}
	if got.header.Get("x-amz-meta-user") != "42" {
		t.Errorf("x-amz-meta-user = %q", got.header.Get("x-amz-meta-user"))
	}
	if got.header.Get("x-amz-storage-class") != "STANDARD" {
		t.Errorf("x-amz-storage-class = %q", got.header.Get("x-amz-storage-class"))
	}
	if got.header.Get("Content-Encoding") != "" {
		t.Errorf("Content-Encoding = %q, want empty", got.header.Get("Content-Encoding"))
	}
	if got.header.Get("x-amz-decoded-content-length") != "" {
		t.Error("x-amz-decoded-content-length leaked upstream")
	}
	if got.header.Get("x-amz-content-sha256") != "UNSIGNED-PAYLOAD" {
		t.Errorf("x-amz-content-sha256 = %q", got.header.Get("x-amz-content-sha256"))
	}
	if authz := got.header.Get("Authorization"); !strings.HasPrefix(authz, "AWS4-HMAC-SHA256 Credential=admin-key/") {
		t.Errorf("Authorization = %q, want the backend key", authz)
	}
	if strings.Contains(got.header.Get("Authorization"), testAccessKey) {
		t.Error("client access key leaked to the backend")
	}

	line := logs.String()
	if !strings.Contains(line, `"status":200`) || !strings.Contains(line, `"method":"PUT"`) {
		t.Errorf("access log = %s", line)
	}
	if !strings.Contains(line, `"in":`+strconv.Itoa(len(payload))) {
		t.Errorf("access log input bytes = %s", line)
	}
	if strings.Contains(strings.ToLower(line), "authorization") {
		t.Errorf("access log contains authorization: %s", line)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &entry); err != nil {
		t.Fatalf("access log is not JSON: %v", err)
	}
}

func TestStreamingPutWithTrailer(t *testing.T) {
	t.Parallel()

	payload := []byte("trailer payload")
	be := &backend{}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	rec := serve(h, streamingRequest(t, "PUT", "/media/key", payload, http.Header{
		"X-Amz-Checksum-Crc32c": {"sOO8/Q=="},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	requests := be.requests()
	if len(requests) != 1 || !bytes.Equal(requests[0].body, payload) {
		t.Fatalf("backend requests = %+v", requests)
	}
}

func TestGetRange(t *testing.T) {
	t.Parallel()

	be := &backend{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-9/100")
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", "Wed, 22 Jul 2026 00:00:00 GMT")
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("0123456789"))
	}}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	r := signedRequest(t, "GET", "/media/2026/file.png")
	r.Header.Set("Range", "bytes=0-9")
	rec := serve(h, r)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.String() != "0123456789" {
		t.Errorf("body = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 0-9/100" {
		t.Errorf("Content-Range = %q", got)
	}
	if got := rec.Header().Get("ETag"); got != `"etag"` {
		t.Errorf("ETag = %q", got)
	}
	if got := be.requests()[0].header.Get("Range"); got != "bytes=0-9" {
		t.Errorf("upstream Range = %q", got)
	}
}

func TestHeadHasNoBody(t *testing.T) {
	t.Parallel()

	be := &backend{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "123")
		w.Header().Set("ETag", `"etag"`)
		w.WriteHeader(http.StatusOK)
	}}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	rec := serve(h, signedRequest(t, "HEAD", "/media/2026/file.png"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD body = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Length"); got != "123" {
		t.Errorf("Content-Length = %q", got)
	}
}

func TestBucketQueryPassthrough(t *testing.T) {
	t.Parallel()

	be := &backend{}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	rec := serve(h, signedRequest(t, "GET", "/media?list-type=2&prefix=2026%2F07&max-keys=10"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	requests := be.requests()
	if len(requests) != 1 {
		t.Fatalf("backend requests = %d", len(requests))
	}
	got := requests[0]
	if got.path != "/media" {
		t.Errorf("path = %q", got.path)
	}
	if got.query.Get("list-type") != "2" || got.query.Get("prefix") != "2026/07" || got.query.Get("max-keys") != "10" {
		t.Errorf("query = %v", got.query)
	}
}

func TestCopySource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source string
		status int
	}{
		{name: "leading slash", source: "/media/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA.png", status: http.StatusOK},
		{name: "minio style", source: "media/2026/file.png", status: http.StatusOK},
		{name: "with version", source: "media/2026/file.png?versionId=abc", status: http.StatusOK},
		{name: "fully encoded", source: "%2Fmedia%2F2026%2Ffile.png", status: http.StatusOK},
		{name: "foreign bucket", source: "/slink-backup/secret", status: http.StatusForbidden},
		{name: "foreign bucket encoded", source: "%2Fslink-backup%2Fsecret", status: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			be := &backend{}
			srv := httptest.NewServer(be)
			defer srv.Close()
			h, _ := newGateway(t, srv.URL, 0)

			r := httptest.NewRequest("PUT", "/media/copy.png", nil)
			r.Header.Set("x-amz-content-sha256", auth.EmptyPayloadHash)
			r.Header.Set("x-amz-copy-source", tt.source)
			testsign.Sign(r, testCreds, time.Now())

			rec := serve(h, r)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.status, rec.Body.String())
			}
			if tt.status == http.StatusOK {
				if got := be.requests()[0].header.Get("x-amz-copy-source"); got != tt.source {
					t.Errorf("x-amz-copy-source = %q, want %q", got, tt.source)
				}
			}
		})
	}
}

func TestResponseHopByHopHeadersDropped(t *testing.T) {
	t.Parallel()

	be := &backend{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "X-Secret")
		w.Header().Set("X-Secret", "value")
		w.Header().Set("Keep-Alive", "timeout=5")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("body"))
	}}
	srv := httptest.NewServer(be)
	defer srv.Close()
	h, _ := newGateway(t, srv.URL, 0)

	rec := serve(h, signedRequest(t, "GET", "/media/key"))
	if rec.Code != http.StatusOK || rec.Body.String() != "body" {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"Connection", "X-Secret", "Keep-Alive"} {
		if got := rec.Header().Get(name); got != "" {
			t.Errorf("%s = %q, want dropped", name, got)
		}
	}
}
