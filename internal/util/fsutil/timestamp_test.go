package fsutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTimestamp(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	got := Timestamp(time.Date(2026, 1, 2, 3, 4, 5, 0, loc))
	if want := "20260101T190405Z"; got != want {
		t.Fatalf("Timestamp = %s，期望 %s", got, want)
	}
}

func TestPruneTimestampedDirs(t *testing.T) {
	root := t.TempDir()
	for i := range 13 {
		name := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format("20060102T150405Z")
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "keep-me"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PruneTimestampedDirs(root, 10); err != nil {
		t.Fatalf("PruneTimestampedDirs: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if e.Name() == "keep-me" {
			continue
		}
		count++
	}
	if count != 10 {
		t.Fatalf("保留目录数 = %d, want 10", count)
	}
	if _, err := os.Stat(filepath.Join(root, "keep-me")); err != nil {
		t.Fatal("非时间戳目录不应被删除")
	}
}
