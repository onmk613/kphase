package utils

import (
	"bytes"
	"testing"
)

func TestWriteJSONIsDeterministic(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, map[string]int{"b": 2, "a": 1}); err != nil {
		t.Fatal(err)
	}
	const want = "{\n  \"a\": 1,\n  \"b\": 2\n}\n"
	if buf.String() != want {
		t.Fatalf("WriteJSON = %q, want %q", buf.String(), want)
	}
}
