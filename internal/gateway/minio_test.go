package gateway_test

import (
	"bytes"
	"crypto/sha256"
	"hash"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	mdsigner "github.com/minio/minio-go/v7/pkg/signer"
)

type sha256Hasher struct{ hash.Hash }

func (sha256Hasher) Close() {}

// TestMinioGoStreamingCompatibility drives the gateway with a request signed by
// the real minio-go streaming signer, the client Mattermost uses.
func TestMinioGoStreamingCompatibility(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte("Mattermost attachment "), 10_000) // ~210 KiB

	tests := []struct {
		name    string
		trailer http.Header
	}{
		{name: "payload", trailer: nil},
		{name: "payload-trailer", trailer: http.Header{"x-amz-checksum-crc32c": {"sOO8/Q=="}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			be := &backend{}
			srv := httptest.NewServer(be)
			defer srv.Close()
			h, _ := newGateway(t, srv.URL, 0)

			req := httptest.NewRequest("PUT", "/media/2026/file.bin", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/octet-stream")
			if tt.trailer != nil {
				req.Trailer = tt.trailer
			}
			signed := mdsigner.StreamingSignV4(req,
				testAccessKey, testSecretKey, "", testRegion,
				int64(len(payload)), time.Now().UTC(), sha256Hasher{sha256.New()})

			rec := serve(h, signed)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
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
		})
	}
}
