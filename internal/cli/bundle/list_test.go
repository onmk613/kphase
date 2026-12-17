package bundle

import "testing"

func TestImageStatus(t *testing.T) {
	tests := []struct {
		name      string
		platforms []string
		target    string
		want      string
	}{
		{"no local layout", nil, "linux/amd64", "missing"},
		{"target platform", []string{"linux/amd64"}, "linux/amd64", "ok"},
		{"legacy entry without platform", []string{""}, "linux/amd64", "ok"},
		{"only other platform", []string{"linux/arm64"}, "linux/amd64", "missing"},
		{"multi-arch picks target", []string{"linux/arm64", "linux/amd64"}, "linux/amd64", "ok"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageStatus(tc.platforms, tc.target); got != tc.want {
				t.Fatalf("imageStatus(%v, %q) = %q, want %q",
					tc.platforms, tc.target, got, tc.want)
			}
		})
	}
}
