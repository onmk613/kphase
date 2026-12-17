package runtime

import (
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
)

// binaryNames 把 Binary 列表压成名字列表，便于断言。
func binaryNames(bins []Binary) []string {
	out := make([]string, 0, len(bins))
	for _, b := range bins {
		out = append(out, b.Name)
	}
	return out
}

// TestNewProviderReturnsContainerdProvider 固定 node.runtime 只有 containerd 一种实现。
func TestNewProviderReturnsContainerdProvider(t *testing.T) {
	prov := NewProvider(containerdSpec(), Options{})
	cp, ok := prov.(*containerdProvider)
	if !ok {
		t.Fatalf("provider 类型是 %T，期望 *containerdProvider", prov)
	}
	if got := cp.Name(); got != ComponentContainerd {
		t.Errorf("Name() = %q，期望 %q", got, ComponentContainerd)
	}
}

// TestNewProviderDefaultsPlugins 默认构造会补齐 Report/Commands/Services，避免 nil panic。
func TestNewProviderDefaultsPlugins(t *testing.T) {
	prov := NewProvider(containerdSpec(), Options{})
	cp := prov.(*containerdProvider)
	if cp.opts.installDir() == "" || cp.opts.commands() == nil || cp.opts.services() == nil || cp.opts.reporter() == nil {
		t.Fatalf("默认值未补齐: %+v", cp.opts)
	}
	if cp.opts.installDir() != "/usr/local/bin" {
		t.Errorf("默认安装目录 = %q，期望 /usr/local/bin", cp.opts.installDir())
	}
}

// TestProviderImplementsInterface 编译期确认 provider 实现了 Provider。
func TestProviderImplementsInterface(t *testing.T) {
	var _ Provider = (*containerdProvider)(nil)
}

// TestBinariesMatchBOM 固定运行时二进制的清单、顺序与版本来源：
// 版本必须来自 BOM，否则 Check 的缺失判据失效。
func TestBinariesMatchBOM(t *testing.T) {
	cdVersion := bom.MustLoad().ComponentVersion("containerd")
	bins := Binaries(bom.MustLoad())
	want := []string{"containerd", "containerd-shim-runc-v2", "runc", "ctr"}
	if names := binaryNames(bins); !slices.Equal(names, want) {
		t.Fatalf("Binaries() = %v，期望 %v", names, want)
	}
	for _, b := range bins {
		if b.Component == "" || b.Category == "" || !b.Required {
			t.Errorf("%s 缺少 component/category/required: %+v", b.Name, b)
		}
		if b.Name == "containerd" && b.Version != cdVersion {
			t.Errorf("containerd 版本 = %q，期望 %q", b.Version, cdVersion)
		}
	}
}

// TestBinariesMissingBOMVersion 没有 BOM 时版本为空，Check 会因此判定未就绪。
func TestBinariesMissingBOMVersion(t *testing.T) {
	for _, b := range Binaries(nil) {
		if b.Version != "" {
			t.Errorf("%s 的版本应为空，实际 %q", b.Name, b.Version)
		}
	}
}
