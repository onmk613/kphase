package ocilayout

import (
	"context"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
)

// TestSaveImagesSkipsExisting：layout 里已有同 ref + 平台时不重复追加。
func TestSaveImagesSkipsExisting(t *testing.T) {
	dir := t.TempDir()
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	ref := "registry.k8s.io/pause:3.10.2"
	plat := v1.Platform{OS: "linux", Architecture: "amd64"}
	if err := lp.AppendImage(empty.Image, layout.WithAnnotations(map[string]string{RefNameAnnotation: ref}), layout.WithPlatform(plat)); err != nil {
		t.Fatal(err)
	}
	// 已存在：不应触发任何拉取（这里没有网络，拉取会失败）。
	if err := SaveImages(context.Background(), []string{ref}, dir, "linux/amd64"); err != nil {
		t.Fatalf("已存在的镜像应跳过: %v", err)
	}
	entries, err := ReadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("index 条目 = %d，期望仍为 1：%+v", len(entries), entries)
	}
}

// TestPlatformMatchesIgnoresUnspecifiedVariant 固定平台比较口径：
// pack 的 --arch 只给 os/arch，index 里 arm64 条目常带 variant v8。
func TestPlatformMatchesIgnoresUnspecifiedVariant(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"linux/arm64/v8", "linux/arm64", true},
		{"linux/arm64/v8", "linux/arm64/v8", true},
		{"linux/arm64/v8", "linux/arm64/v7", false},
		{"linux/amd64", "linux/arm64", false},
		{"", "linux/amd64", true},
		{"linux/amd64", "", true},
		{"linux/amd64/v2", "linux/amd64/v3", false},
	}
	for _, tc := range cases {
		if got := PlatformMatches(tc.have, tc.want); got != tc.ok {
			t.Errorf("PlatformMatches(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.ok)
		}
	}
}

// TestSaveImagesSkipsVariantOnlyMismatch 固定：layout 里已有 linux/arm64/v8，
// 请求 linux/arm64（未指定 variant）时视为已存在，不再重复拉取。
func TestSaveImagesSkipsVariantOnlyMismatch(t *testing.T) {
	dir := t.TempDir()
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	ref := "registry.k8s.io/pause:3.10.2"
	plat := v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	if err := lp.AppendImage(empty.Image, layout.WithAnnotations(map[string]string{RefNameAnnotation: ref}), layout.WithPlatform(plat)); err != nil {
		t.Fatal(err)
	}
	if err := SaveImages(context.Background(), []string{ref}, dir, "linux/arm64"); err != nil {
		t.Fatalf("variant 不同的已存在镜像不应触发拉取: %v", err)
	}
}
