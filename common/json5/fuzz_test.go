package json5

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// The trimmer rewrites in place (comments / trailing commas become
// spaces), so output length must equal input length and it must
// terminate on any byte soup, including unterminated strings and
// block comments.
func FuzzTrimNodeReader(f *testing.F) {
	seeds := []string{
		`{"a":1,}`,
		"// hi\n{\"a\":\"//not comment\"}",
		`/* unterminated`,
		`{"a":"unterminated`,
		`{"a":"esc\"aped",}`,
		`,,,]}`,
		`/*/`,
		"/",
		"",
		strings.Repeat("/*", 1000),
		strings.Repeat(`"\\`, 1000),
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		out, err := io.ReadAll(NewTrimNodeReader(bytes.NewReader(data)))
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != len(data) {
			t.Fatalf("length changed %d -> %d", len(data), len(out))
		}
	})
}

// Regression: prep buffered the underlying reader unbounded, so the
// callers' 10MB LimitReader did not stop a huge config / remote
// Include stream from OOMing the process.
func TestTrimNodeReaderOversized(t *testing.T) {
	big := bytes.Repeat([]byte(" "), MaxInputBytes+1)
	if _, err := io.ReadAll(NewTrimNodeReader(bytes.NewReader(big))); err == nil {
		t.Fatal("expected oversized input error")
	}
}
