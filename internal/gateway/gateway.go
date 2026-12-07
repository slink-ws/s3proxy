// Package gateway is the HTTP handler that authenticates, filters and proxies
// S3 requests to a single backend bucket.
package gateway

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"slink.ws/s3proxy/internal/accesslog"
	"slink.ws/s3proxy/internal/auth"
	"slink.ws/s3proxy/internal/chunked"
	"slink.ws/s3proxy/internal/upstream"
)

// Verifier is implemented by auth.Verifier.
type Verifier interface {
	Verify(*http.Request) (*auth.Result, error)
}

// Upstream is implemented by upstream.Client.
type Upstream interface {
	Do(context.Context, *upstream.Request) (*http.Response, error)
}

// Config holds handler dependencies.
type Config struct {
	Bucket    string
	MaxBytes  int64
	Verifier  Verifier
	Upstream  Upstream
	AccessLog *accesslog.Logger
	Logger    *slog.Logger
}

// Handler proxies one bucket.
type Handler struct {
	bucket    string
	maxBytes  int64
	verifier  Verifier
	upstream  Upstream
	accesslog *accesslog.Logger
	logger    *slog.Logger
}

// New builds a Handler.
func New(cfg Config) (*Handler, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("gateway: bucket is required")
	}
	if cfg.Verifier == nil {
		return nil, errors.New("gateway: verifier is required")
	}
	if cfg.Upstream == nil {
		return nil, errors.New("gateway: upstream is required")
	}
	if cfg.AccessLog == nil {
		return nil, errors.New("gateway: access log is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Handler{
		bucket:    cfg.Bucket,
		maxBytes:  cfg.MaxBytes,
		verifier:  cfg.Verifier,
		upstream:  cfg.Upstream,
		accesslog: cfg.AccessLog,
		logger:    logger,
	}, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	entry := accesslog.Entry{
		Method: r.Method,
		Remote: remoteHost(r.RemoteAddr),
	}
	counter := &countingReader{}
	defer func() {
		entry.Status = sw.status
		entry.In = counter.n
		entry.Out = sw.n
		entry.MS = time.Since(start).Milliseconds()
		h.accesslog.Log(entry)
	}()

	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		sw.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(sw, "ok")
		return
	}

	bucket, key, s3err := parsePath(r.URL)
	if s3err != nil {
		h.fail(sw, s3err, r.URL.EscapedPath())
		return
	}
	entry.Bucket = bucket
	entry.Key = key

	result, err := h.verifier.Verify(r)
	if err != nil {
		h.failAuth(sw, err, r.URL.EscapedPath())
		return
	}

	if bucket != h.bucket {
		h.fail(sw, &s3Error{
			Status:  http.StatusForbidden,
			Code:    "AccessDenied",
			Message: "access to this bucket is denied",
		}, r.URL.EscapedPath())
		return
	}

	if !allowedMethod(r.Method) {
		sw.Header().Set("Allow", "GET, HEAD, PUT, POST, DELETE")
		h.fail(sw, &s3Error{
			Status:  http.StatusMethodNotAllowed,
			Code:    "MethodNotAllowed",
			Message: "the specified method is not allowed against this resource",
		}, r.URL.EscapedPath())
		return
	}

	if r.Method == http.MethodPut && key == "" && r.URL.RawQuery == "" {
		h.fail(sw, &s3Error{
			Status:  http.StatusBadRequest,
			Code:    "InvalidRequest",
			Message: "object key is required",
		}, r.URL.EscapedPath())
		return
	}

	streaming := isStreaming(r, result.PayloadHash)
	decodedLen, s3err := decodedContentLength(r, streaming)
	if s3err != nil {
		h.fail(sw, s3err, r.URL.EscapedPath())
		return
	}
	if h.maxBytes > 0 && decodedLen > h.maxBytes {
		h.fail(sw, &s3Error{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "EntityTooLarge",
			Message: fmt.Sprintf("object exceeds the %d byte limit", h.maxBytes),
		}, r.URL.EscapedPath())
		return
	}

	header := forwardedHeader(r, result.PayloadHash)
	if s3err := h.checkCopySource(r, header); s3err != nil {
		h.fail(sw, s3err, r.URL.EscapedPath())
		return
	}

	body, contentLength, s3err := requestBody(r, result, streaming, decodedLen, h.maxBytes)
	if s3err != nil {
		h.fail(sw, s3err, r.URL.EscapedPath())
		return
	}

	ureq := &upstream.Request{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawPath:       r.URL.EscapedPath(),
		RawQuery:      r.URL.RawQuery,
		Header:        header,
		ContentLength: contentLength,
	}
	if body != nil {
		counter.r = body
		ureq.Body = counter
	}

	resp, err := h.upstream.Do(r.Context(), ureq)
	if err != nil {
		h.failUpstream(sw, err, r.URL.EscapedPath())
		return
	}
	defer resp.Body.Close()

	copyResponseHeaders(sw.Header(), resp.Header)
	sw.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		if _, err := io.Copy(sw, resp.Body); err != nil {
			h.logger.Warn("copy response body", "err", err)
		}
	}
}

func (h *Handler) fail(w *statusWriter, e *s3Error, resource string) {
	writeS3Error(w, e.Status, e.Code, e.Message, resource)
}

func (h *Handler) failAuth(w *statusWriter, err error, resource string) {
	var authErr *auth.Error
	if errors.As(err, &authErr) {
		status := http.StatusForbidden
		if authErr.Code == "InvalidRequest" {
			status = http.StatusBadRequest
		}
		writeS3Error(w, status, authErr.Code, authErr.Message, resource)
		return
	}
	h.logger.Error("verify request", "err", err)
	writeS3Error(w, http.StatusInternalServerError, "InternalError", "internal authentication error", resource)
}

func (h *Handler) failUpstream(w *statusWriter, err error, resource string) {
	var chunkErr *chunked.Error
	if errors.As(err, &chunkErr) {
		writeS3Error(w, chunkErr.Status, chunkErr.Code, chunkErr.Message, resource)
		return
	}
	if errors.Is(err, errBodyTooLarge) {
		writeS3Error(w, http.StatusRequestEntityTooLarge, "EntityTooLarge", "object exceeds the size limit", resource)
		return
	}
	var netErr net.Error
	if (errors.As(err, &netErr) && netErr.Timeout()) || errors.Is(err, context.DeadlineExceeded) {
		h.logger.Warn("upstream timeout", "err", err)
		writeS3Error(w, http.StatusGatewayTimeout, "SlowDown", "the backend timed out", resource)
		return
	}
	h.logger.Warn("upstream error", "err", err)
	writeS3Error(w, http.StatusBadGateway, "InternalError", "the backend request failed", resource)
}

// parsePath splits /<bucket>/<key> from the escaped URL without normalising.
func parsePath(u *url.URL) (bucket, key string, e *s3Error) {
	escaped := u.EscapedPath()
	if escaped == "" || escaped == "/" {
		return "", "", &s3Error{
			Status:  http.StatusForbidden,
			Code:    "AccessDenied",
			Message: "bucket-less requests are not allowed",
		}
	}

	path := u.Path
	if strings.Contains(path, "//") || strings.Contains(path, "\\") {
		return "", "", invalidPath()
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == ".." {
			return "", "", invalidPath()
		}
	}

	rest := strings.TrimPrefix(path, "/")
	if rest == "" {
		return "", "", &s3Error{
			Status:  http.StatusForbidden,
			Code:    "AccessDenied",
			Message: "bucket-less requests are not allowed",
		}
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return rest[:idx], rest[idx+1:], nil
	}
	return rest, "", nil
}

func invalidPath() *s3Error {
	return &s3Error{
		Status:  http.StatusBadRequest,
		Code:    "InvalidRequest",
		Message: "object key contains a forbidden path segment",
	}
}

func allowedMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPost, http.MethodDelete:
		return true
	default:
		return false
	}
}

// isStreaming reports whether the body is aws-chunked framed.
func isStreaming(r *http.Request, payloadHash string) bool {
	return strings.HasPrefix(payloadHash, "STREAMING-") || headerHasToken(r.Header, "Content-Encoding", "aws-chunked")
}

// decodedContentLength returns the length of the body after aws-chunked
// decoding, or -1 when it is not known.
func decodedContentLength(r *http.Request, streaming bool) (int64, *s3Error) {
	if raw := r.Header.Get("x-amz-decoded-content-length"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return 0, &s3Error{
				Status:  http.StatusBadRequest,
				Code:    "InvalidRequest",
				Message: "malformed x-amz-decoded-content-length header",
			}
		}
		return n, nil
	}
	if streaming {
		// The framed Content-Length is not the object size.
		return -1, nil
	}
	if r.ContentLength >= 0 {
		return r.ContentLength, nil
	}
	return -1, nil
}

// requestBody returns the reader to forward and the upstream Content-Length.
func requestBody(r *http.Request, result *auth.Result, streaming bool, decodedLen, maxBytes int64) (io.Reader, int64, *s3Error) {
	var body io.Reader
	if r.Body != nil && r.Body != http.NoBody {
		body = r.Body
	}

	contentLength := decodedLen
	if streaming {
		if !strings.HasPrefix(result.PayloadHash, "STREAMING-") {
			return nil, 0, &s3Error{
				Status:  http.StatusBadRequest,
				Code:    "InvalidRequest",
				Message: "aws-chunked body without a streaming payload hash",
			}
		}
		if body == nil {
			return nil, 0, &s3Error{
				Status:  http.StatusBadRequest,
				Code:    "InvalidRequest",
				Message: "streaming request without a body",
			}
		}
		body = chunked.NewReader(body, chunked.Config{
			SigningKey:    result.SigningKey,
			AMZDate:       result.AMZDate,
			Scope:         result.Scope,
			SeedSignature: result.SeedSignature,
			Trailer:       strings.HasSuffix(result.PayloadHash, "-TRAILER"),
			ExpectedSize:  decodedLen,
		})
	}
	if body == nil {
		return nil, 0, nil
	}
	if maxBytes > 0 {
		body = &limitReader{r: body, remain: maxBytes}
	}
	return body, contentLength, nil
}

// forwardedHeader builds the upstream headers: only the allowlisted client
// headers survive, and every incoming signing header is dropped.
func forwardedHeader(r *http.Request, payloadHash string) http.Header {
	header := make(http.Header)
	copyHeader(header, r.Header, "Content-Type")
	copyHeader(header, r.Header, "Content-MD5")
	copyHeader(header, r.Header, "Range")
	copyHeader(header, r.Header, "If-Match")
	copyHeader(header, r.Header, "If-None-Match")
	copyHeader(header, r.Header, "If-Modified-Since")
	copyHeader(header, r.Header, "If-Unmodified-Since")
	copyHeader(header, r.Header, "x-amz-copy-source")
	copyHeader(header, r.Header, "x-amz-storage-class")

	for name, values := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-amz-meta-") {
			for _, value := range values {
				header.Add(name, value)
			}
		}
	}

	if encoding := stripEncodingToken(r.Header.Get("Content-Encoding"), "aws-chunked"); encoding != "" {
		header.Set("Content-Encoding", encoding)
	}
	return header
}

func copyHeader(dst, src http.Header, name string) {
	for _, value := range src.Values(name) {
		dst.Add(name, value)
	}
}

func headerHasToken(header http.Header, name, token string) bool {
	for _, value := range header.Values(name) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// stripEncodingToken removes token from a comma separated header value.
func stripEncodingToken(value, token string) string {
	if value == "" {
		return ""
	}
	var kept []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" || strings.EqualFold(part, token) {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, ",")
}

// checkCopySource rejects CopyObject from another bucket.
func (h *Handler) checkCopySource(r *http.Request, header http.Header) *s3Error {
	source := r.Header.Get("x-amz-copy-source")
	if source == "" {
		return nil
	}
	bucket, err := copySourceBucket(source)
	if err != nil {
		return &s3Error{
			Status:  http.StatusBadRequest,
			Code:    "InvalidRequest",
			Message: "malformed x-amz-copy-source header",
		}
	}
	if bucket != h.bucket {
		return &s3Error{
			Status:  http.StatusForbidden,
			Code:    "AccessDenied",
			Message: "copy source bucket is not allowed",
		}
	}
	header.Set("x-amz-copy-source", source)
	return nil
}

func copySourceBucket(source string) (string, error) {
	trimmed := strings.TrimPrefix(source, "/")
	if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	segment := trimmed
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		segment = trimmed[:idx]
	}
	decoded, err := url.PathUnescape(segment)
	if err != nil {
		return "", fmt.Errorf("unescape copy source: %w", err)
	}
	// Some clients percent-encode the whole source, e.g. %2Fbucket%2Fkey.
	if idx := strings.IndexByte(decoded, '/'); idx >= 0 {
		decoded = strings.TrimPrefix(decoded, "/")
		if idx := strings.IndexByte(decoded, '/'); idx >= 0 {
			decoded = decoded[:idx]
		}
	}
	if decoded == "" || decoded == "." || decoded == ".." {
		return "", errors.New("empty copy source bucket")
	}
	return decoded, nil
}

func copyResponseHeaders(dst, src http.Header) {
	for _, value := range src.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			src.Del(strings.TrimSpace(name))
		}
	}
	for name, values := range src {
		for _, value := range values {
			dst.Add(name, value)
		}
	}
	for _, name := range []string{
		"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		dst.Del(name)
	}
}

func remoteHost(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

var errBodyTooLarge = errors.New("request body exceeds limit")

// limitReader fails with errBodyTooLarge once more than remain bytes are read.
type limitReader struct {
	r      io.Reader
	remain int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.remain <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, errBodyTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > l.remain {
		p = p[:l.remain]
	}
	n, err := l.r.Read(p)
	l.remain -= int64(n)
	return n, err
}

// countingReader counts bytes read from the client body.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// statusWriter records the response status and body size.
type statusWriter struct {
	http.ResponseWriter
	status int
	n      int64
	wrote  bool
}

func (w *statusWriter) WriteHeader(status int) {
	if !w.wrote {
		w.status = status
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.wrote = true
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

// s3Error is an S3 XML error response.
type s3Error struct {
	Status  int
	Code    string
	Message string
}

type errorResponse struct {
	XMLName  xml.Name `xml:"Error"`
	Code     string   `xml:"Code"`
	Message  string   `xml:"Message"`
	Resource string   `xml:"Resource,omitempty"`
}

func writeS3Error(w http.ResponseWriter, status int, code, message, resource string) {
	body, err := xml.Marshal(errorResponse{Code: code, Message: message, Resource: resource})
	if err != nil {
		body = []byte(`<Error><Code>InternalError</Code></Error>`)
	}
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append([]byte(xml.Header), body...))
}
