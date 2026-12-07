// Package auth verifies client SigV4 header signatures and derives the
// signing key used to check aws-chunked chunk signatures.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	signingAlgorithm = "AWS4-HMAC-SHA256"
	signatureService = "s3"
	scopeTerminator  = "aws4_request"
	amzDateFormat    = "20060102T150405Z"
	scopeDateFormat  = "20060102"

	amzDateHeader       = "x-amz-date"
	amzContentSHA256    = "x-amz-content-sha256"
	authorizationHeader = "Authorization"

	// UnsignedPayload is accepted as a payload hash value.
	UnsignedPayload = "UNSIGNED-PAYLOAD"
	// EmptyPayloadHash is sha256 of an empty body.
	EmptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	defaultMaxSkew = 15 * time.Minute
)

// Error is an S3 error raised during authentication.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func accessDenied(msg string) error {
	return &Error{Code: "AccessDenied", Message: msg}
}

func signatureMismatch(msg string) error {
	return &Error{Code: "SignatureDoesNotMatch", Message: msg}
}

// Config holds verifier settings.
type Config struct {
	AccessKey string
	SecretKey string
	Region    string
	// MaxSkew bounds the accepted difference between x-amz-date and now.
	MaxSkew time.Duration
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Verifier checks client requests against a single gateway key.
type Verifier struct {
	accessKey string
	secretKey string
	region    string
	maxSkew   time.Duration
	now       func() time.Time
}

// New builds a Verifier.
func New(cfg Config) *Verifier {
	skew := cfg.MaxSkew
	if skew <= 0 {
		skew = defaultMaxSkew
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Verifier{
		accessKey: cfg.AccessKey,
		secretKey: cfg.SecretKey,
		region:    cfg.Region,
		maxSkew:   skew,
		now:       now,
	}
}

// Result describes a verified request and carries the material needed to
// validate aws-chunked chunk signatures.
type Result struct {
	AccessKey     string
	AMZDate       string
	Scope         string
	SigningKey    []byte
	SeedSignature string
	PayloadHash   string
	SignedTime    time.Time
}

// Verify checks the SigV4 header signature of r.
func (v *Verifier) Verify(r *http.Request) (*Result, error) {
	for key := range r.URL.Query() {
		if strings.EqualFold(key, "X-Amz-Signature") || strings.EqualFold(key, "Signature") {
			return nil, accessDenied("presigned requests are not supported")
		}
	}

	authHeader := r.Header.Get(authorizationHeader)
	if authHeader == "" {
		return nil, accessDenied("missing Authorization header")
	}
	credential, signedHeaders, signature, err := parseAuthorization(authHeader)
	if err != nil {
		return nil, err
	}

	parts := strings.Split(credential, "/")
	if len(parts) != 5 {
		return nil, signatureMismatch("malformed credential scope")
	}
	accessKey, scopeDate, scopeRegion, scopeService, scopeTerm := parts[0], parts[1], parts[2], parts[3], parts[4]
	if subtle.ConstantTimeCompare([]byte(accessKey), []byte(v.accessKey)) != 1 {
		return nil, accessDenied("unknown access key")
	}
	if scopeRegion != v.region || scopeService != signatureService || scopeTerm != scopeTerminator || scopeDate == "" {
		return nil, signatureMismatch("credential scope does not match the gateway")
	}

	amzDate := r.Header.Get(amzDateHeader)
	if amzDate == "" {
		return nil, accessDenied("missing x-amz-date header")
	}
	signedTime, err := time.Parse(amzDateFormat, amzDate)
	if err != nil {
		return nil, accessDenied("malformed x-amz-date header")
	}
	if signedTime.Format(scopeDateFormat) != scopeDate {
		return nil, signatureMismatch("credential scope date does not match x-amz-date")
	}
	if skew := v.now().Sub(signedTime); skew > v.maxSkew || skew < -v.maxSkew {
		return nil, &Error{
			Code:    "RequestTimeTooSkewed",
			Message: fmt.Sprintf("the difference between the request time and the current time is too large (%s)", v.maxSkew),
		}
	}

	payloadHash := r.Header.Get(amzContentSHA256)
	if payloadHash == "" {
		payloadHash = EmptyPayloadHash
	}
	if !validPayloadHash(payloadHash) {
		return nil, &Error{Code: "InvalidRequest", Message: "unsupported x-amz-content-sha256 value"}
	}

	names, err := parseSignedHeaders(signedHeaders)
	if err != nil {
		return nil, err
	}

	canonicalRequest := buildCanonicalRequest(r, names, payloadHash)
	scope := strings.Join(parts[1:], "/")
	signingKey := SigningKey(v.secretKey, scopeDate, scopeRegion, scopeService)
	expected := sign(signingKey, stringToSign(amzDate, scope, canonicalRequest))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(expected)), []byte(strings.ToLower(signature))) != 1 {
		return nil, signatureMismatch("the request signature we calculated does not match the signature you provided")
	}

	return &Result{
		AccessKey:     accessKey,
		AMZDate:       amzDate,
		Scope:         scope,
		SigningKey:    signingKey,
		SeedSignature: strings.ToLower(signature),
		PayloadHash:   payloadHash,
		SignedTime:    signedTime,
	}, nil
}

func parseAuthorization(header string) (credential, signedHeaders, signature string, err error) {
	prefix := signingAlgorithm + " "
	if !strings.HasPrefix(header, prefix) {
		return "", "", "", accessDenied("unsupported Authorization algorithm")
	}
	for _, part := range strings.Split(header[len(prefix):], ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "Credential="):
			credential = strings.TrimPrefix(part, "Credential=")
		case strings.HasPrefix(part, "SignedHeaders="):
			signedHeaders = strings.TrimPrefix(part, "SignedHeaders=")
		case strings.HasPrefix(part, "Signature="):
			signature = strings.TrimPrefix(part, "Signature=")
		}
	}
	if credential == "" || signedHeaders == "" || signature == "" {
		return "", "", "", accessDenied("malformed Authorization header")
	}
	if _, err := hex.DecodeString(signature); err != nil || len(signature) != 64 {
		return "", "", "", signatureMismatch("malformed signature")
	}
	return credential, signedHeaders, signature, nil
}

func parseSignedHeaders(raw string) ([]string, error) {
	names := strings.Split(raw, ";")
	for _, name := range names {
		if name == "" {
			return nil, accessDenied("empty SignedHeaders entry")
		}
	}
	for _, name := range names {
		if name == "host" {
			return names, nil
		}
	}
	return nil, accessDenied("SignedHeaders must include host")
}

func validPayloadHash(value string) bool {
	switch value {
	case UnsignedPayload:
		return true
	}
	if strings.HasPrefix(value, "STREAMING-AWS4-HMAC-SHA256-PAYLOAD") {
		return true
	}
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func buildCanonicalRequest(r *http.Request, names []string, payloadHash string) string {
	canonicalURI := r.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	var b strings.Builder
	b.WriteString(r.Method)
	b.WriteByte('\n')
	b.WriteString(canonicalURI)
	b.WriteByte('\n')
	b.WriteString(canonicalQuery(r.URL.Query()))
	b.WriteByte('\n')
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(trimAll(headerValue(r, name)))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(strings.Join(names, ";"))
	b.WriteByte('\n')
	b.WriteString(payloadHash)
	return b.String()
}

// headerValue returns the value used in the canonical request for name.
func headerValue(r *http.Request, name string) string {
	switch name {
	case "host":
		return r.Host
	case "content-length":
		if values := r.Header.Values(name); len(values) > 0 {
			return strings.Join(values, ",")
		}
		if r.ContentLength >= 0 {
			return strconv.FormatInt(r.ContentLength, 10)
		}
		return ""
	default:
		return strings.Join(r.Header.Values(name), ",")
	}
}

// canonicalQuery encodes and sorts the query string the way SigV4 requires.
func canonicalQuery(values url.Values) string {
	type param struct{ key, value string }
	params := make([]param, 0, len(values))
	for key, vals := range values {
		if len(vals) == 0 {
			params = append(params, param{key: awsEncode(key)})
			continue
		}
		for _, value := range vals {
			params = append(params, param{key: awsEncode(key), value: awsEncode(value)})
		}
	}
	sort.Slice(params, func(i, j int) bool {
		if params[i].key != params[j].key {
			return params[i].key < params[j].key
		}
		return params[i].value < params[j].value
	})

	var b strings.Builder
	for i, p := range params {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.key)
		b.WriteByte('=')
		b.WriteString(p.value)
	}
	return b.String()
}

func awsEncode(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func trimAll(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// SigningKey derives the SigV4 signing key for a credential scope.
func SigningKey(secret, date, region, service string) []byte {
	dateKey := hmacSHA256([]byte("AWS4"+secret), date)
	regionKey := hmacSHA256(dateKey, region)
	serviceKey := hmacSHA256(regionKey, service)
	return hmacSHA256(serviceKey, scopeTerminator)
}

func stringToSign(amzDate, scope, canonicalRequest string) string {
	sum := sha256.Sum256([]byte(canonicalRequest))
	return strings.Join([]string{
		signingAlgorithm,
		amzDate,
		scope,
		hex.EncodeToString(sum[:]),
	}, "\n")
}

func sign(signingKey []byte, payload string) string {
	return hex.EncodeToString(hmacSHA256(signingKey, payload))
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}
