package pack

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
)

func TestParseArchSpec(t *testing.T) {
	cases := []struct {
		in       string
		wantOS   string
		wantArch []string
		wantErr  bool
	}{
		{"", DefaultOS, []string{DefaultArch}, false},
		{"amd64", "linux", []string{"amd64"}, false},
		{"linux/amd64", "linux", []string{"amd64"}, false},
		{"linux/arm64", "linux", []string{"arm64"}, false},
		{"amd64,arm64", "linux", []string{"amd64", "arm64"}, false},
		{"linux/amd64,linux/arm64", "linux", []string{"amd64", "arm64"}, false},
		{"amd64,amd64", "linux", []string{"amd64"}, false},
		{"/amd64", "linux", []string{"amd64"}, false},
		// 不支持的 OS、以及多个不同 OS 混写都必须报错（以前后者会静默覆盖）。
		{"darwin/arm64", "", nil, true},
		{"linux/amd64,darwin/arm64", "", nil, true},
		{"linux/amd64,linux/arm64,linux/", "", nil, true},
	}
	for _, tc := range cases {
		osName, archs, err := ParseArchSpec(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseArchSpec(%q) 期望报错", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseArchSpec(%q): %v", tc.in, err)
			continue
		}
		if osName != tc.wantOS {
			t.Errorf("ParseArchSpec(%q) os = %s, want %s", tc.in, osName, tc.wantOS)
		}
		if len(archs) != len(tc.wantArch) {
			t.Errorf("ParseArchSpec(%q) archs = %v, want %v", tc.in, archs, tc.wantArch)
			continue
		}
		for i := range archs {
			if archs[i] != tc.wantArch[i] {
				t.Errorf("ParseArchSpec(%q) archs = %v, want %v", tc.in, archs, tc.wantArch)
				break
			}
		}
	}
}

func TestRunRejectsUnknownArch(t *testing.T) {
	if _, err := Run(context.Background(), Options{Archs: []string{"s390x"}}); err == nil {
		t.Fatal("BOM 不支持的架构必须报错")
	}
}

// TestRunOfflineRequiresCache 确认 --offline 不会悄悄联网：缓存缺失时必须失败。
func TestRunOfflineRequiresCache(t *testing.T) {
	b, err := bom.Parse([]byte(testBOM))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), Options{
		BOM:       b,
		CacheRoot: t.TempDir(),
		OutDir:    t.TempDir(),
		Archs:     []string{"amd64"},
		Offline:   true,
	})
	if err == nil {
		t.Fatal("--offline 且缓存缺失时必须报错")
	}
}

func TestRunRejectsOfflineRefresh(t *testing.T) {
	if _, err := Run(context.Background(), Options{Offline: true, Refresh: true, OutDir: t.TempDir(), CacheRoot: t.TempDir()}); err == nil {
		t.Fatal("--offline 与 --refresh 同时使用必须报错")
	}
}

// TestEffectiveBOMRoutesWarnings：库代码不直接写 stderr，告警交给调用方的 warn。
func TestEffectiveBOMRoutesWarnings(t *testing.T) {
	dir := t.TempDir()
	c := clusterconfig.DefaultCluster()
	c.Images.ComponentVersions = map[string]string{"coredns": "v1.14.7"}
	raw, err := clusterconfig.MarshalCluster(c)
	if err != nil {
		t.Fatal(err)
	}
	clusterPath := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(clusterPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	b, err := EffectiveBOM("", clusterPath, func(w string) { got = append(got, w) })
	if err != nil {
		t.Fatalf("EffectiveBOM: %v", err)
	}
	if b.ComponentVersion("coredns") != "v1.14.7" {
		t.Fatalf("coredns = %s", b.ComponentVersion("coredns"))
	}
	if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "coredns") {
		t.Fatalf("告警应经 warn 回调给出: %v", got)
	}
	// warn 为 nil 时静默，不 panic。
	if _, err := EffectiveBOM("", clusterPath, nil); err != nil {
		t.Fatal(err)
	}
	// 坏的自定义 BOM 要报错，而不是 panic。
	badBOM := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badBOM, []byte("release: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EffectiveBOM(badBOM, "", nil); err == nil {
		t.Fatal("非法 BOM 必须报错")
	}
}
