package accesslog

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLog(t *testing.T) {
	t.Parallel()

	longKey := strings.Repeat("a", 600)
	var buf bytes.Buffer
	logger := New(&buf)
	logger.Log(Entry{
		Method: "PUT",
		Bucket: "media",
		Key:    "2026/07/22/Снимок экрана.png",
		Status: 200,
		In:     42,
		Out:    0,
		MS:     7,
		Remote: "10.89.0.5",
	})
	logger.Log(Entry{Method: "GET", Key: longKey, Status: 206})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("wrote %d lines, want 2", len(lines))
	}

	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, field := range []string{"ts", "method", "bucket", "key", "status", "in", "out", "ms", "remote"} {
		if _, ok := first[field]; !ok {
			t.Errorf("missing field %q in %v", field, first)
		}
	}
	if first["key"] != "2026/07/22/Снимок экрана.png" {
		t.Errorf("key = %v", first["key"])
	}
	if first["in"] != float64(42) || first["ms"] != float64(7) {
		t.Errorf("counters = %v", first)
	}

	var second Entry
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(second.Key) != maxKeyBytes {
		t.Errorf("long key length = %d, want %d", len(second.Key), maxKeyBytes)
	}
	if strings.Contains(buf.String(), "Authorization") {
		t.Error("log contains Authorization")
	}
}

func TestTruncateKeyKeepsValidUTF8(t *testing.T) {
	t.Parallel()

	// Each rune is two bytes, so the cut lands in the middle of a rune.
	key := strings.Repeat("я", 300)
	got := truncateKey(key)
	if len(got) > maxKeyBytes {
		t.Fatalf("len = %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated key is not valid UTF-8")
	}
}
