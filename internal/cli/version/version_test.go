package version_test

import (
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli"
	"github.com/onmk613/kphase/internal/cli/clitest"
)

// TestVersionTextCanonicalOrder 检查文本输出沿用 BOM 的规范组件顺序。
func TestVersionTextCanonicalOrder(t *testing.T) {
	out, err := clitest.ExecuteRoot(t, cli.NewRootCmd, "version")
	if err != nil {
		t.Fatalf("version: %v\n%s", err, out)
	}
	b := bom.MustLoad()
	got := textComponents(t, out)
	names := make([]string, 0, len(got))
	for _, c := range got {
		names = append(names, c.name)
		if c.version != b.ComponentVersion(c.name) {
			t.Fatalf("%s 的版本 = %q, want %q", c.name, c.version, b.ComponentVersion(c.name))
		}
	}
	if want := b.Names(); !slices.Equal(names, want) {
		t.Fatalf("组件顺序 = %v, want %v", names, want)
	}
}
