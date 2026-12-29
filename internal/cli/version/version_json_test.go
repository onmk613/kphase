package version_test

import (
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli"
	"github.com/onmk613/kphase/internal/cli/clitest"
	"github.com/onmk613/kphase/internal/jsonx"
)

// TestVersionJSONComponents 检查 JSON 输出仍携带完整的组件版本对象。
func TestVersionJSONComponents(t *testing.T) {
	out, err := clitest.ExecuteRoot(t, cli.NewRootCmd, "version", "--output", "json")
	if err != nil {
		t.Fatalf("version --output json: %v\n%s", err, out)
	}
	var payload struct {
		Components map[string]string `json:"components"`
	}
	if err := jsonx.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("version --output json 不是合法 JSON: %v\n%s", err, out)
	}
	b := bom.MustLoad()
	if len(payload.Components) != len(b.Components) {
		t.Fatalf("components 数量 = %d, want %d", len(payload.Components), len(b.Components))
	}
	for _, name := range b.Names() {
		if got, want := payload.Components[name], b.ComponentVersion(name); got != want {
			t.Fatalf("components[%q] = %q, want %q", name, got, want)
		}
	}
}
