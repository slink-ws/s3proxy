package chunked

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"slink.ws/s3proxy/internal/testsign"
)

var testSigned = testsign.Signed{
	AMZDate:       "20231207T101112Z",
	Scope:         "20231207/default/s3/aws4_request",
	SigningKey:    []byte("0123456789abcdef0123456789abcdef"),
	SeedSignature: strings.Repeat("a", 64),
}

func configFor(signed testsign.Signed, trailer bool, expected int64) Config {
	return Config{
		SigningKey:    signed.SigningKey,
		AMZDate:       signed.AMZDate,
		Scope:         signed.Scope,
		SeedSignature: signed.SeedSignature,
		Trailer:       trailer,
		ExpectedSize:  expected,
	}
}

func cyrillicData(n int) []byte {
	unit := []byte("Снимок экрана 2026-07-22 ")
	var out []byte
	for len(out) < n {
		out = append(out, unit...)
	}
	return out[:n]
}

func TestReader(t *testing.T) {
	t.Parallel()

	big := make([]byte, 200*1024)
	for i := range big {
		big[i] = byte(i % 251)
	}

	tests := []struct {
		name     string
		data     []byte
		trailer  http.Header
		mutate   func(body []byte, cfg *Config) []byte
		want     []byte
		wantCode string
	}{
		{
			name: "single chunk",
			data: []byte("hello aws-chunked"),
		},
		{
			name: "many chunks",
			data: big,
		},
		{
			name: "exact chunk multiple",
			data: make([]byte, testsign.ChunkSize),
		},
		{
			name: "cyrillic",
			data: cyrillicData(5000),
		},
		{
			name:    "trailer",
			data:    []byte("payload with trailer"),
			trailer: http.Header{"X-Amz-Checksum-Crc32c": {"sOO8/Q=="}},
		},
		{
			name:     "bad hex size",
			data:     []byte("data"),
			wantCode: "InvalidRequest",
			mutate: func(body []byte, _ *Config) []byte {
				return append([]byte("zz;chunk-signature="+strings.Repeat("a", 64)+"\r\n"), []byte("data\r\n0;chunk-signature="+strings.Repeat("a", 64)+"\r\n\r\n")...)
			},
		},
		{
			name:     "truncated data",
			data:     []byte("truncated payload"),
			wantCode: "InvalidRequest",
			mutate: func(body []byte, _ *Config) []byte {
				return body[:len(body)/2]
			},
		},
		{
			name:     "truncated header",
			data:     []byte("payload"),
			wantCode: "InvalidRequest",
			mutate: func(body []byte, _ *Config) []byte {
				return body[:5]
			},
		},
		{
			name:     "tampered byte",
			data:     []byte("sensitive payload"),
			wantCode: "SignatureDoesNotMatch",
			mutate: func(body []byte, _ *Config) []byte {
				out := append([]byte(nil), body...)
				out[strings.Index(string(out), "\r\n")+2] ^= 0x01
				return out
			},
		},
		{
			name:     "wrong seed signature",
			data:     []byte("payload"),
			wantCode: "SignatureDoesNotMatch",
			mutate: func(body []byte, cfg *Config) []byte {
				cfg.SeedSignature = strings.Repeat("b", 64)
				return body
			},
		},
		{
			name:     "trailer without signature",
			data:     []byte("payload"),
			trailer:  http.Header{"X-Amz-Checksum-Crc32c": {"sOO8/Q=="}},
			wantCode: "InvalidRequest",
			mutate: func(body []byte, _ *Config) []byte {
				idx := strings.Index(string(body), "x-amz-trailer-signature")
				return body[:idx]
			},
		},
		{
			name:     "garbage after final chunk",
			data:     []byte("payload"),
			wantCode: "InvalidRequest",
			mutate: func(body []byte, _ *Config) []byte {
				return append(body, []byte("extra")...)
			},
		},
		{
			name:     "declared length mismatch",
			data:     []byte("payload"),
			wantCode: "InvalidRequest",
			mutate: func(body []byte, cfg *Config) []byte {
				cfg.ExpectedSize = 3
				return body
			},
		},
		{
			name:     "chunk above the cap",
			data:     []byte("payload"),
			wantCode: "InvalidRequest",
			mutate: func(_ []byte, _ *Config) []byte {
				return []byte(fmt.Sprintf("%x;chunk-signature=%s\r\n", MaxChunkSize+1, strings.Repeat("a", 64)))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			signed := testSigned
			cfg := configFor(signed, tt.trailer != nil, int64(len(tt.data)))
			body := testsign.EncodeChunked(tt.data, signed, tt.trailer)
			if tt.mutate != nil {
				body = tt.mutate(body, &cfg)
			}

			got, err := io.ReadAll(NewReader(strings.NewReader(string(body)), cfg))
			if tt.wantCode != "" {
				var chunkErr *Error
				if !errors.As(err, &chunkErr) {
					t.Fatalf("ReadAll() error = %v, want *chunked.Error %s", err, tt.wantCode)
				}
				if chunkErr.Code != tt.wantCode {
					t.Fatalf("ReadAll() code = %q, want %q", chunkErr.Code, tt.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadAll() = %v", err)
			}
			if string(got) != string(tt.data) {
				t.Fatalf("decoded %d bytes, want %d", len(got), len(tt.data))
			}
		})
	}
}

func TestReaderEmptyBody(t *testing.T) {
	t.Parallel()

	cfg := configFor(testSigned, false, 0)
	body := testsign.EncodeChunked(nil, testSigned, nil)
	got, err := io.ReadAll(NewReader(strings.NewReader(string(body)), cfg))
	if err != nil {
		t.Fatalf("ReadAll() = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("decoded %d bytes, want 0", len(got))
	}
}

func TestReaderUnknownExpectedSize(t *testing.T) {
	t.Parallel()

	cfg := configFor(testSigned, false, -1)
	body := testsign.EncodeChunked([]byte("abc"), testSigned, nil)
	got, err := io.ReadAll(NewReader(strings.NewReader(string(body)), cfg))
	if err != nil {
		t.Fatalf("ReadAll() = %v", err)
	}
	if string(got) != "abc" {
		t.Fatalf("decoded %q", got)
	}
}
