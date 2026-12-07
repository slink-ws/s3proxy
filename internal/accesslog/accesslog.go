// Package accesslog writes one JSON line per proxied request.
package accesslog

import (
	"encoding/json"
	"io"
	"sync"
	"time"
	"unicode/utf8"
)

// maxKeyBytes caps the logged object key.
const maxKeyBytes = 512

// Entry is a single request log record. It never carries credentials.
type Entry struct {
	TS     string `json:"ts"`
	Method string `json:"method"`
	Bucket string `json:"bucket"`
	Key    string `json:"key"`
	Status int    `json:"status"`
	In     int64  `json:"in"`
	Out    int64  `json:"out"`
	MS     int64  `json:"ms"`
	Remote string `json:"remote"`
}

// Logger serialises entries to a single writer.
type Logger struct {
	mu  sync.Mutex
	enc *json.Encoder
}

// New returns a logger writing to w.
func New(w io.Writer) *Logger {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return &Logger{enc: enc}
}

// Log writes one entry. It is safe for concurrent use.
func (l *Logger) Log(e Entry) {
	if l == nil {
		return
	}
	e.Key = truncateKey(e.Key)
	if e.TS == "" {
		e.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// A short write or a closed log sink must not break the proxy.
	_ = l.enc.Encode(e)
}

func truncateKey(key string) string {
	if len(key) <= maxKeyBytes {
		return key
	}
	cut := maxKeyBytes
	for cut > 0 && !utf8.RuneStart(key[cut]) {
		cut--
	}
	return key[:cut]
}
