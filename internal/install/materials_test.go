package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/jsonx"
)

func writeMeta(t *testing.T, opts *Options, meta *artifact.Meta) {
	t.Helper()
	dir := opts.Paths.ArtifactDir(opts.Release)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := artifact.MarshalMeta(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, artifact.MetaName), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyMaterialsRejectsVersionDrift(t *testing.T) {
	b := bom.MustLoad()
	opts := &Options{
		BOM:     b,
		Release: b.Release,
		Paths:   constants.Paths{Root: t.TempDir()},
	}
	meta := &artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       b.Release,
		Kubernetes:    b.Kubernetes,
		OS:            "linux",
		Arch:          "amd64",
		Components:    []artifact.ComponentEntry{{Name: "kubelet", Version: b.ComponentVersion("kubelet")}},
	}
	writeMeta(t, opts, meta)
	if err := verifyMaterials(opts); err != nil {
		t.Fatalf("一致物料不应报错: %v", err)
	}

	meta.Kubernetes = "v1.30.0"
	// 绕过 MarshalMeta 的校验，模拟旧 producer 写出的不一致 meta；load 时
	// artifact 的严格校验已经会先拒绝它，verifyMaterials 自己也有第二道检查。
	raw, err := jsonx.MarshalIndent(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.Paths.ArtifactDir(opts.Release), artifact.MetaName), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyMaterials(opts); err == nil || !strings.Contains(err.Error(), "Kubernetes") {
		t.Fatalf("Kubernetes 漂移必须被拒绝，got %v", err)
	}

	meta.Kubernetes = b.Kubernetes
	meta.Components = []artifact.ComponentEntry{{Name: "kubelet", Version: "v1.30.0"}}
	writeMeta(t, opts, meta)
	if err := verifyMaterials(opts); err == nil || !strings.Contains(err.Error(), "kubelet") {
		t.Fatalf("组件版本漂移必须被拒绝，got %v", err)
	}
}
