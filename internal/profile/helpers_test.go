package profile_test

import (
	"testing"

	"github.com/onmk613/kphase/internal/profile"
)

func load(t *testing.T) *profile.Profile {
	t.Helper()
	p, err := profile.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return p
}
