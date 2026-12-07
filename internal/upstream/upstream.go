// Package upstream builds signed requests to the S3 backend.
package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	serviceName      = "s3"
	unsignedPayload  = "UNSIGNED-PAYLOAD"
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// Payload modes accepted by Config.PayloadMode.
const (
	ModeUnsigned = "unsigned"
	ModeHash     = "hash"
)

// Config holds upstream client settings.
type Config struct {
	Endpoint    *url.URL
	Region      string
	AccessKey   string
	SecretKey   string
	PayloadMode string
	// TempDir overrides os.TempDir for the hash payload mode.
	TempDir string
	// Client overrides the HTTP client (tests).
	Client *http.Client
}

// Request is a backend request. Path and RawPath come from the incoming URL
// and are forwarded without normalisation.
type Request struct {
	Method        string
	Path          string
	RawPath       string
	RawQuery      string
	Header        http.Header
	Body          io.Reader
	ContentLength int64
}

// Client signs and executes requests against the fixed backend endpoint.
type Client struct {
	endpoint *url.URL
	region   string
	creds    aws.Credentials
	hashMode bool
	tempDir  string
	client   *http.Client
	signer   *v4.Signer
	now      func() time.Time
}

// New builds a Client.
func New(cfg Config) (*Client, error) {
	if cfg.Endpoint == nil {
		return nil, errors.New("upstream: endpoint is required")
	}
	if cfg.Endpoint.Scheme != "http" && cfg.Endpoint.Scheme != "https" {
		return nil, errors.New("upstream: endpoint scheme must be http or https")
	}
	if cfg.Region == "" {
		return nil, errors.New("upstream: region is required")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("upstream: credentials are required")
	}

	var hashMode bool
	switch cfg.PayloadMode {
	case "", ModeUnsigned:
	case ModeHash:
		hashMode = true
	default:
		return nil, fmt.Errorf("upstream: unknown payload mode %q", cfg.PayloadMode)
	}

	c := &Client{
		endpoint: cfg.Endpoint,
		region:   cfg.Region,
		creds: aws.Credentials{
			AccessKeyID:     cfg.AccessKey,
			SecretAccessKey: cfg.SecretKey,
		},
		hashMode: hashMode,
		tempDir:  cfg.TempDir,
		client:   cfg.Client,
		// S3 requires the path to be escaped exactly once, so the signer
		// must not escape the already escaped URL path again.
		signer: v4.NewSigner(func(o *v4.SignerOptions) {
			o.DisableURIPathEscaping = true
		}),
		now: time.Now,
	}
	if c.client == nil {
		c.client = &http.Client{
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout:   10 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConnsPerHost:   16,
				// Bodies are proxied byte for byte; never let the transport
				// add Accept-Encoding and transparently decode responses.
				DisableCompression: true,
			},
			// The backend is fixed; never follow redirects.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return c, nil
}

// Do signs req and executes it. The caller owns the response body.
func (c *Client) Do(ctx context.Context, req *Request) (*http.Response, error) {
	target := *c.endpoint
	target.Path = req.Path
	target.RawPath = req.RawPath
	target.RawQuery = req.RawQuery

	header := req.Header
	if header == nil {
		header = make(http.Header)
	}

	hr := &http.Request{
		Method:        req.Method,
		URL:           &target,
		Header:        header,
		Host:          target.Host,
		ContentLength: req.ContentLength,
	}
	if req.Body != nil {
		hr.Body = io.NopCloser(req.Body)
	}

	payloadHash := unsignedPayload
	if c.hashMode {
		hash, cleanup, err := c.spool(hr)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		payloadHash = hash
	}
	header.Set("x-amz-content-sha256", payloadHash)

	if err := c.signer.SignHTTP(ctx, c.creds, hr, payloadHash, serviceName, c.region, c.now().UTC()); err != nil {
		return nil, fmt.Errorf("upstream: sign request: %w", err)
	}
	resp, err := c.client.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("upstream: %w", err)
	}
	return resp, nil
}

// spool copies the body to a temporary file, returns its sha256 and rewires
// the request to send the spooled file. The returned cleanup removes the file.
func (c *Client) spool(hr *http.Request) (string, func(), error) {
	if hr.Body == nil {
		return emptyPayloadHash, func() {}, nil
	}
	file, err := os.CreateTemp(c.tempDir, "s3proxy-payload-*")
	if err != nil {
		return "", nil, fmt.Errorf("upstream: spool body: %w", err)
	}
	name := file.Name()
	cleanup := func() {
		file.Close()
		os.Remove(name)
	}

	hasher := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hasher), hr.Body)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("upstream: spool body: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("upstream: rewind body: %w", err)
	}
	hr.Body = file
	hr.ContentLength = size
	return hex.EncodeToString(hasher.Sum(nil)), cleanup, nil
}
