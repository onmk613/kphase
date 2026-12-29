package bom

import (
	"slices"
	"testing"
)

func TestKubeVIPBinaryComponent(t *testing.T) {
	b := MustLoad()
	c, ok := b.Component("kube-vip")
	if !ok {
		t.Fatal("BOM 缺少 kube-vip 组件")
	}
	if c.Version != "v1.3.3" {
		t.Fatalf("kube-vip version = %q", c.Version)
	}
	if c.Category != CategoryLB || !slices.Equal(c.Binaries, []string{"kube-vip"}) {
		t.Fatalf("kube-vip component = %+v", c)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		got, err := b.SourceURL("kube-vip", arch)
		if err != nil {
			t.Fatal(err)
		}
		want := "https://github.com/kube-vip/kube-vip/releases/download/v1.3.3/kube-vip-linux-" + arch
		if got != want {
			t.Fatalf("SourceURL(%s) = %q, want %q", arch, got, want)
		}
	}
}
