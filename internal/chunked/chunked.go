// Package chunked decodes aws-chunked request bodies and verifies the
// per-chunk and trailer signatures.
package chunked

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	// MaxChunkSize is the hard cap for a single chunk buffer.
	MaxChunkSize = 16 << 20

	payloadAlgorithm = "AWS4-HMAC-SHA256-PAYLOAD"
	trailerAlgorithm = "AWS4-HMAC-SHA256-TRAILER"
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	chunkSignatureExtension = "chunk-signature="
	trailerSignatureHeader  = "x-amz-trailer-signature"

	maxHeaderLine  = 4096
	maxTrailerLine = 16
)

// Error is a decoding error with the HTTP status and S3 code to return.
type Error struct {
	Status  int
	Code    string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

func malformed(format string, args ...any) *Error {
	return &Error{Status: 400, Code: "InvalidRequest", Message: fmt.Sprintf(format, args...)}
}

func badSignature(message string) *Error {
	return &Error{Status: 403, Code: "SignatureDoesNotMatch", Message: message}
}

// Config describes the signature chain of a streaming upload.
type Config struct {
	// SigningKey is derived from the client secret and the credential scope.
	SigningKey []byte
	// AMZDate is the x-amz-date value, e.g. 20231207T101112Z.
	AMZDate string
	// Scope is the credential scope, e.g. 20231207/default/s3/aws4_request.
	Scope string
	// SeedSignature is the Signature from the Authorization header.
	SeedSignature string
	// Trailer enables trailer parsing after the final chunk.
	Trailer bool
	// ExpectedSize is x-amz-decoded-content-length, or -1 when unknown.
	ExpectedSize int64
}

// Reader decodes an aws-chunked body, buffering at most one chunk.
type Reader struct {
	br      *bufio.Reader
	cfg     Config
	prevSig string

	chunk []byte
	off   int

	decoded int64
	done    bool
	err     error
}

// NewReader wraps r. Reading it yields the decoded payload.
func NewReader(r io.Reader, cfg Config) *Reader {
	prev := cfg.SeedSignature
	if prev == "" {
		prev = strings.Repeat("0", 64)
	}
	return &Reader{
		br:      bufio.NewReaderSize(r, 4096),
		cfg:     cfg,
		prevSig: prev,
	}
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	for r.off >= len(r.chunk) {
		if r.done {
			return 0, io.EOF
		}
		if err := r.next(); err != nil {
			r.err = err
			return 0, err
		}
	}
	n := copy(p, r.chunk[r.off:])
	r.off += n
	r.decoded += int64(n)
	return n, nil
}

func (r *Reader) next() error {
	line, err := r.readLine()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return malformed("unexpected end of chunked body")
		}
		return err
	}
	size, signature, err := parseChunkHeader(line)
	if err != nil {
		return err
	}
	if size > MaxChunkSize {
		return malformed("chunk size %d exceeds limit %d", size, MaxChunkSize)
	}

	if cap(r.chunk) < int(size) {
		r.chunk = make([]byte, size)
	} else {
		r.chunk = r.chunk[:size]
	}
	if size > 0 {
		if _, err := io.ReadFull(r.br, r.chunk); err != nil {
			return malformed("short chunk data: %v", err)
		}
		if err := r.expectCRLF(); err != nil {
			return err
		}
	}

	want := chunkSignature(r.cfg.SigningKey, r.cfg.AMZDate, r.cfg.Scope, r.prevSig, r.chunk)
	if subtle.ConstantTimeCompare([]byte(want), []byte(signature)) != 1 {
		return badSignature("chunk signature does not match")
	}
	r.prevSig = signature
	r.off = 0

	if size == 0 {
		if r.cfg.Trailer {
			err = r.verifyTrailer()
		} else {
			err = r.expectBlankLine()
		}
		if err != nil {
			return err
		}
		r.done = true
		if r.cfg.ExpectedSize >= 0 && r.decoded != r.cfg.ExpectedSize {
			return malformed("decoded body length %d does not match x-amz-decoded-content-length %d",
				r.decoded, r.cfg.ExpectedSize)
		}
	}
	return nil
}

func parseChunkHeader(line string) (int64, string, error) {
	parts := strings.Split(line, ";")
	size, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 16, 64)
	if err != nil || size < 0 {
		return 0, "", malformed("malformed chunk size")
	}
	signature := ""
	for _, extension := range parts[1:] {
		extension = strings.TrimSpace(extension)
		if value, ok := strings.CutPrefix(extension, chunkSignatureExtension); ok {
			signature = value
		}
	}
	if len(signature) != 64 {
		return 0, "", malformed("missing chunk signature")
	}
	if _, err := hex.DecodeString(signature); err != nil {
		return 0, "", malformed("malformed chunk signature")
	}
	return size, signature, nil
}

func (r *Reader) readLine() (string, error) {
	var line []byte
	for {
		fragment, err := r.br.ReadSlice('\n')
		line = append(line, fragment...)
		if len(line) > maxHeaderLine {
			return "", malformed("chunk header line too long")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return "", err
		}
		break
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return string(line), nil
}

func (r *Reader) expectCRLF() error {
	var crlf [2]byte
	if _, err := io.ReadFull(r.br, crlf[:]); err != nil {
		return malformed("missing chunk terminator: %v", err)
	}
	if crlf != [2]byte{'\r', '\n'} {
		return malformed("chunk is not terminated by CRLF")
	}
	return nil
}

func (r *Reader) expectBlankLine() error {
	line, err := r.readLine()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return malformed("missing end of chunked body")
		}
		return err
	}
	if line != "" {
		return malformed("unexpected data after the final chunk")
	}
	return r.expectEOF()
}

// verifyTrailer checks the trailer signature and rejects trailing garbage.
func (r *Reader) verifyTrailer() error {
	var data []string
	signature := ""
	for {
		line, err := r.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		if line == "" {
			// minio-go writes a blank line between trailers and the
			// signature; accept it anywhere before the signature.
			if signature != "" {
				break
			}
			continue
		}
		if len(data) >= maxTrailerLine {
			return malformed("too many trailer lines")
		}
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), trailerSignatureHeader) {
			signature = strings.TrimSpace(value)
			continue
		}
		data = append(data, line)
	}
	if signature == "" {
		return malformed("missing %s trailer", trailerSignatureHeader)
	}

	var trailer strings.Builder
	for _, line := range data {
		trailer.WriteString(line)
		trailer.WriteByte('\n')
	}
	want := trailerSignature(r.cfg.SigningKey, r.cfg.AMZDate, r.cfg.Scope, r.prevSig, []byte(trailer.String()))
	if subtle.ConstantTimeCompare([]byte(want), []byte(signature)) != 1 {
		return badSignature("trailer signature does not match")
	}
	return r.expectEOF()
}

// expectEOF rejects any data after the final chunk.
func (r *Reader) expectEOF() error {
	var b [1]byte
	for {
		n, err := r.br.Read(b[:])
		if n > 0 {
			return malformed("unexpected data after the final chunk")
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return malformed("reading past the final chunk: %v", err)
		}
	}
}

func chunkSignature(signingKey []byte, amzDate, scope, previous string, data []byte) string {
	payload := strings.Join([]string{
		payloadAlgorithm,
		amzDate,
		scope,
		previous,
		emptyPayloadHash,
		sha256Hex(data),
	}, "\n")
	return hex.EncodeToString(hmacSHA256(signingKey, []byte(payload)))
}

func trailerSignature(signingKey []byte, amzDate, scope, previous string, trailer []byte) string {
	payload := strings.Join([]string{
		trailerAlgorithm,
		amzDate,
		scope,
		previous,
		sha256Hex(trailer),
	}, "\n")
	return hex.EncodeToString(hmacSHA256(signingKey, []byte(payload)))
}

func hmacSHA256(key, value []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(value)
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
