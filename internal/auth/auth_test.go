package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"slink.ws/s3proxy/internal/testsign"
)

const (
	testAccessKey = "gateway-client"
	testSecretKey = "gateway-secret"
	testRegion    = "default"
)

var testCreds = testsign.Credentials{AccessKey: testAccessKey, SecretKey: testSecretKey, Region: testRegion}

func testVerifier(now time.Time) *Verifier {
	return New(Config{
		AccessKey: testAccessKey,
		SecretKey: testSecretKey,
		Region:    testRegion,
		Now:       func() time.Time { return now },
	})
}

func signedRequest(t *testing.T, target string, at time.Time, creds testsign.Credentials) *http.Request {
	t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("x-amz-content-sha256", EmptyPayloadHash)
	testsign.Sign(r, creds, at)
	return r
}

// TestVerifyAWSReferenceVector checks the signature against the published
// SigV4 example (AWS "Example: Signature Calculation").
func TestVerifyAWSReferenceVector(t *testing.T) {
	t.Parallel()

	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	r := httptest.NewRequest("GET", "http://examplebucket.s3.amazonaws.com/test.txt", nil)
	r.Header.Set("Range", "bytes=0-9")
	r.Header.Set("x-amz-content-sha256", EmptyPayloadHash)
	r.Header.Set("x-amz-date", "20130524T000000Z")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, "+
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, "+
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41")

	v := New(Config{
		AccessKey: "AKIAIOSFODNN7EXAMPLE",
		SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Region:    "us-east-1",
		Now:       func() time.Time { return now },
	})
	result, err := v.Verify(r)
	if err != nil {
		t.Fatalf("Verify() = %v", err)
	}
	if result.Scope != "20130524/us-east-1/s3/aws4_request" {
		t.Errorf("Scope = %q", result.Scope)
	}
	if result.SeedSignature != "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41" {
		t.Errorf("SeedSignature = %q", result.SeedSignature)
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	now := time.Date(2023, 12, 7, 10, 16, 0, 0, time.UTC)

	tests := []struct {
		name     string
		build    func(t *testing.T) *http.Request
		wantCode string
	}{
		{
			name: "valid header signature",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/2026/file.png", now, testCreds)
			},
		},
		{
			name: "valid signature with query and unicode key",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/%D0%A1%D0%BD%D0%B8%D0%BC%D0%BE%D0%BA%20x.png?partNumber=2&uploadId=a%2Bb", now, testCreds)
			},
		},
		{
			name: "valid streaming payload hash",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := httptest.NewRequest("PUT", "/media/file.bin", nil)
				r.Header.Set("x-amz-content-sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
				r.Header.Set("Content-Encoding", "aws-chunked")
				r.Header.Set("x-amz-decoded-content-length", "10")
				testsign.Sign(r, testCreds, now)
				return r
			},
		},
		{
			name: "wrong access key",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/file.png", now, testsign.Credentials{
					AccessKey: "other-key", SecretKey: testSecretKey, Region: testRegion,
				})
			},
			wantCode: "AccessDenied",
		},
		{
			name: "tampered signature",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := signedRequest(t, "/media/file.png", now, testCreds)
				header := r.Header.Get("Authorization")
				return replaceHeader(r, "Authorization", header[:len(header)-4]+"0000")
			},
			wantCode: "SignatureDoesNotMatch",
		},
		{
			name: "missing host in signed headers",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := signedRequest(t, "/media/file.png", now, testCreds)
				header := strings.Replace(r.Header.Get("Authorization"), "SignedHeaders=host;", "SignedHeaders=", 1)
				return replaceHeader(r, "Authorization", header)
			},
			wantCode: "AccessDenied",
		},
		{
			name: "expired date",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/file.png", now.Add(-16*time.Minute), testCreds)
			},
			wantCode: "RequestTimeTooSkewed",
		},
		{
			name: "future date",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/file.png", now.Add(16*time.Minute), testCreds)
			},
			wantCode: "RequestTimeTooSkewed",
		},
		{
			name: "presigned query",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := signedRequest(t, "/media/file.png", now, testCreds)
				r.URL.RawQuery = "X-Amz-Signature=deadbeef"
				return r
			},
			wantCode: "AccessDenied",
		},
		{
			name: "missing authorization",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return httptest.NewRequest("GET", "/media/file.png", nil)
			},
			wantCode: "AccessDenied",
		},
		{
			name: "wrong region",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				return signedRequest(t, "/media/file.png", now, testsign.Credentials{
					AccessKey: testAccessKey, SecretKey: testSecretKey, Region: "us-east-1",
				})
			},
			wantCode: "SignatureDoesNotMatch",
		},
		{
			name: "query changed after signing",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := signedRequest(t, "/media/file.png?list-type=2", now, testCreds)
				r.URL.RawQuery = "list-type=3"
				return r
			},
			wantCode: "SignatureDoesNotMatch",
		},
		{
			name: "body hash changed after signing",
			build: func(t *testing.T) *http.Request {
				t.Helper()
				r := signedRequest(t, "/media/file.png", now, testCreds)
				r.Header.Set("x-amz-content-sha256", "UNSIGNED-PAYLOAD")
				return r
			},
			wantCode: "SignatureDoesNotMatch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := tt.build(t)
			result, err := testVerifier(now).Verify(r)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Verify() = %v", err)
				}
				if len(result.SigningKey) == 0 || result.SeedSignature == "" {
					t.Fatal("Verify() returned an incomplete result")
				}
				return
			}
			if err == nil {
				t.Fatalf("Verify() = nil, want %s", tt.wantCode)
			}
			var authErr *Error
			if !errors.As(err, &authErr) {
				t.Fatalf("Verify() error type %T, want *auth.Error (%v)", err, err)
			}
			if authErr.Code != tt.wantCode {
				t.Fatalf("Verify() code = %q, want %q", authErr.Code, tt.wantCode)
			}
		})
	}
}

func replaceHeader(r *http.Request, name, value string) *http.Request {
	r.Header.Set(name, value)
	return r
}
