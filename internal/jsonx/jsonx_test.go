package jsonx

import (
	"errors"
	"testing"
)

func TestMarshalIsDeterministic(t *testing.T) {
	v := map[string]int{"z": 1, "a": 2, "m": 3}
	const want = `{"a":2,"m":3,"z":1}`
	for i := range 100 {
		got, err := Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("marshal %d = %s, want %s", i, got, want)
		}
	}
}

func TestMarshalIndent(t *testing.T) {
	got, err := MarshalIndent(map[string]int{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	const want = "{\n  \"a\": 1\n}"
	if string(got) != want {
		t.Fatalf("marshal indent = %q, want %q", got, want)
	}
}

func TestUnmarshalRejectsDuplicateAndTrailing(t *testing.T) {
	var v struct {
		A int `json:"a"`
	}
	if err := Unmarshal([]byte(`{"a":1,"a":2}`), &v); err == nil {
		t.Fatal("duplicate member names must be rejected")
	}
	if err := Unmarshal([]byte(`{"a":1}{"a":2}`), &v); err == nil {
		t.Fatal("trailing JSON value must be rejected")
	}
}

func TestUnmarshalStrictRejectsUnknown(t *testing.T) {
	var v struct {
		A int `json:"a"`
	}
	err := UnmarshalStrict([]byte(`{"a":1,"b":2}`), &v)
	if err == nil {
		t.Fatal("unknown member must be rejected")
	}
	if !errors.Is(err, ErrUnknownName) {
		t.Fatalf("error = %v, want ErrUnknownName", err)
	}
}
