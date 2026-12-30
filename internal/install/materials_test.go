package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/material"
)

func writeMeta(t *testing.T, opts *Options, meta *artifact.Meta) {
	t.Helper()
	dir := opts.Paths.ArtifactDir(opts.MaterialKey)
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
	key, err := material.KeyForNode(b)
	if err != nil {
		t.Fatal(err)
	}
	opts := &Options{
		BOM:         b,
		Release:     b.Release,
		MaterialKey: key,
		Paths:       constants.Paths{Root: t.TempDir()},
	}
	meta := &artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       b.Release,
		MaterialKey:   key,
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
	if err := os.WriteFile(filepath.Join(opts.Paths.ArtifactDir(opts.MaterialKey), artifact.MetaName), append(raw, '\n'), 0o644); err != nil {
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

// TestCheckReleaseMismatchUsesMaterialIdentity 锁定：同一物料线的新修订
// （kp.N.M 的 M 变化）不视为物料变化、不拒绝也不重启组件；物料身份变化
// 默认拒绝，显式放行后把旧物料记入 PreviousRelease。
func TestCheckReleaseMismatchUsesMaterialIdentity(t *testing.T) {
	installed := &clusterconfig.NodeConfig{Release: "v1.37.4-kp.1.0", Material: "v1.37.4-kp.1"}
	same := &Options{Release: "v1.37.4-kp.1.3", MaterialKey: "v1.37.4-kp.1"}
	if err := checkReleaseMismatch(same, installed); err != nil {
		t.Fatalf("同一物料线的修订不应被拒绝: %v", err)
	}
	if same.PreviousRelease != "" {
		t.Fatalf("同一物料不应标记为二进制变化，got PreviousRelease=%q", same.PreviousRelease)
	}

	site := &Options{Release: "v1.37.4-kp.1.3", MaterialKey: "v1.37.4-x-0123456789ab"}
	if err := checkReleaseMismatch(site, installed); err == nil {
		t.Fatal("物料变化默认必须拒绝")
	}
	site.AllowReleaseMismatch = true
	if err := checkReleaseMismatch(site, installed); err != nil {
		t.Fatalf("显式放行后应允许: %v", err)
	}
	if site.PreviousRelease != "v1.37.4-kp.1" {
		t.Fatalf("PreviousRelease = %q, want v1.37.4-kp.1", site.PreviousRelease)
	}

	// 旧 node.yaml 没有 material 字段：按旧 release 的物料线兼容。
	legacy := &clusterconfig.NodeConfig{Release: "v1.37.4-kp.1"}
	if err := checkReleaseMismatch(&Options{Release: "v1.37.4-kp.1.2", MaterialKey: "v1.37.4-kp.1"}, legacy); err != nil {
		t.Fatalf("旧 node.yaml 同一物料线应兼容: %v", err)
	}
}
