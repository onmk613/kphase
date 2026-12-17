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
