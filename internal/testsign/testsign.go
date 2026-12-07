// Package testsign implements SigV4 signing for tests independently of the
// production code, plus an aws-chunked encoder that mirrors minio-go.
package testsign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Credentials are the client credentials used by a test.
type Credentials struct {
	AccessKey string
	SecretKey string
	Region    string
}

// Signed holds the values needed to sign request chunks.
type Signed struct {
	AMZDate       string
	Scope         string
	SigningKey    []byte
	SeedSignature string
}

// Sign signs r in place with a header-based SigV4 signature.
// r.Header must already carry x-amz-content-sha256.
func Sign(r *http.Request, creds Credentials, at time.Time) Signed {
	amzDate := at.UTC().Format("20060102T150405Z")
	r.Header.Set("x-amz-date", amzDate)

	scope := strings.Join([]string{amzDate[:8], creds.Region, "s3", "aws4_request"}, "/")
	names, canonicalHeaders := canonicalHeaders(r)
	canonicalRequest := strings.Join([]string{
		r.Method,
		canonicalURI(r.URL),
		canonicalQuery(r.URL.Query()),
		canonicalHeaders,
		strings.Join(names, ";"),
		r.Header.Get("x-amz-content-sha256"),
	}, "\n")

	sum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(sum[:]),
	}, "\n")

	key := signingKey(creds.SecretKey, amzDate[:8], creds.Region)
	signature := hex.EncodeToString(hmacSHA256(key, []byte(stringToSign)))
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+creds.AccessKey+"/"+scope+
		", SignedHeaders="+strings.Join(names, ";")+", Signature="+signature)

	return Signed{AMZDate: amzDate, Scope: scope, SigningKey: key, SeedSignature: signature}
}

func canonicalURI(u *url.URL) string {
	if escaped := u.EscapedPath(); escaped != "" {
		return escaped
	}
	return "/"
}

func canonicalQuery(values url.Values) string {
	type param struct{ k, v string }
	var params []param
	for key, vals := range values {
		if len(vals) == 0 {
			params = append(params, param{k: escape(key)})
			continue
		}
		for _, value := range vals {
			params = append(params, param{k: escape(key), v: escape(value)})
		}
	}
	sort.Slice(params, func(i, j int) bool {
		if params[i].k != params[j].k {
			return params[i].k < params[j].k
		}
		return params[i].v < params[j].v
	})
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func escape(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func canonicalHeaders(r *http.Request) ([]string, string) {
	excluded := map[string]bool{"authorization": true, "user-agent": true}
	names := []string{"host"}
	for name := range r.Header {
		lower := strings.ToLower(name)
		if excluded[lower] || lower == "host" {
			continue
		}
		names = append(names, lower)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		if name == "host" {
			b.WriteString(r.Host)
		} else {
			b.WriteString(trimAll(strings.Join(r.Header.Values(name), ",")))
		}
		b.WriteByte('\n')
	}
	return names, b.String()
}

func trimAll(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// ChunkSize is the chunk size used by EncodeChunked.
const ChunkSize = 64 * 1024

// EncodeChunked encodes data as an aws-chunked body. When trailers is non-empty
// the body carries a signed trailer block like minio-go does.
func EncodeChunked(data []byte, signed Signed, trailers http.Header) []byte {
	var body []byte
	prev := signed.SeedSignature
	writeChunk := func(chunk []byte, addCRLF bool) {
		sig := ChunkSignature(signed.SigningKey, signed.AMZDate, signed.Scope, prev, chunk)
		body = append(body, []byte(strconv.FormatInt(int64(len(chunk)), 16)+";chunk-signature="+sig+"\r\n")...)
		body = append(body, chunk...)
		if addCRLF {
			body = append(body, '\r', '\n')
		}
		prev = sig
	}
	for offset := 0; offset < len(data); offset += ChunkSize {
		writeChunk(data[offset:min(offset+ChunkSize, len(data))], true)
	}
	writeChunk(nil, len(trailers) == 0)
	if len(trailers) == 0 {
		return body
	}

	keys := make([]string, 0, len(trailers))
	for name := range trailers {
		keys = append(keys, strings.ToLower(name))
	}
	sort.Strings(keys)

	var block strings.Builder
	for _, name := range keys {
		block.WriteString(name)
		block.WriteByte(':')
		block.WriteString(trailers.Get(name))
		block.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(block.String()))
	trailerStringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256-TRAILER",
		signed.AMZDate,
		signed.Scope,
		prev,
		hex.EncodeToString(sum[:]),
	}, "\n")
	trailerSignature := hex.EncodeToString(hmacSHA256(signed.SigningKey, []byte(trailerStringToSign)))

	body = append(body, []byte(block.String())...)
	body = append(body, []byte("\r\nx-amz-trailer-signature:"+trailerSignature+"\r\n\r\n")...)
	return body
}

// ChunkSignature computes the signature of a single data chunk.
func ChunkSignature(key []byte, amzDate, scope, previous string, data []byte) string {
	sum := sha256.Sum256(data)
	empty := sha256.Sum256(nil)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256-PAYLOAD",
		amzDate,
		scope,
		previous,
		hex.EncodeToString(empty[:]),
		hex.EncodeToString(sum[:]),
	}, "\n")
	return hex.EncodeToString(hmacSHA256(key, []byte(stringToSign)))
}

func signingKey(secret, date, region string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(date))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte("s3"))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, value []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(value)
	return mac.Sum(nil)
}
