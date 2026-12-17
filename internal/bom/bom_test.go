package bom

import (
	"strings"
	"testing"
)

func TestParseRejectsKphaseComponent(t *testing.T) {
	const doc = `release: v1.37.4-kp.1
kubernetes: v1.37.4
arch: [amd64]
components:
  kubelet:
    version: v1.37.4
    category: k8s
    binaries: [kubelet]
  kphase:
    version: v1.37.4-kp.1
    category: k8s
    binaries: [kphase]
`
	_, err := Parse([]byte(doc))
	if err == nil || !strings.Contains(err.Error(), "kphase") {
		t.Fatalf("BOM 包含 kphase 时必须拒绝，实际 err=%v", err)
	}
}

// TestParseRejectsReleaseKubernetesMismatch 固定 release 与顶层 kubernetes
// 必须描述同一个 Kubernetes 版本：否则物料目录/节点记录的 release 会与
// 组件版本不一致，而校验却通过。
func TestParseRejectsReleaseKubernetesMismatch(t *testing.T) {
	const doc = `release: v1.37.4-kp.1
kubernetes: v1.38.0
arch: [amd64]
components:
  kubelet:
    version: v1.38.0
    category: k8s
    binaries: [kubelet]
`
	_, err := Parse([]byte(doc))
	if err == nil || !strings.Contains(err.Error(), "bump both together") {
		t.Fatalf("release 与 kubernetes 不一致时必须拒绝，实际 err=%v", err)
	}
}

// TestValidateRejectsBadBinaryNames 锁定 binaries 的名字规则：纯文件名，
// 不能含路径分隔符、".."、空白或控制字符，也不能重复。
func TestValidateRejectsBadBinaryNames(t *testing.T) {
	for _, bin := range []string{"../kubelet", "bin/kubelet", `bin\kubelet`, "kube..let", "kube let", "kubelet\t", "", ".", "..", "kubelet\n"} {
		escaped := strings.ReplaceAll(strings.ReplaceAll(bin, "\\", "\\\\"), "\n", "\\n")
		doc := `release: v1.37.4-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  weird:
    version: v1.0.0
    category: runtime
    binaries: ["` + escaped + `"]
`
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("binary %q 必须被拒绝", bin)
		}
	}
	// 同名重复也拒绝。
	dup := `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  weird:
    version: v1.0.0
    category: runtime
    binaries: [kubelet, kubelet]
`
	if _, err := Parse([]byte(dup)); err == nil {
		t.Error("重复的 binary 必须被拒绝")
	}
	// 正常的文件名通过。
	ok := `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  fine:
    version: v1.0.0
    category: runtime
    binaries: [containerd-shim-runc-v2, ctr]
`
	if _, err := Parse([]byte(ok)); err != nil {
		t.Fatalf("正常 binaries 不应被拒绝: %v", err)
	}
	// notes 字段已删除：严格解析应拒绝它。
	withNotes := `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  coredns:
    version: v1.14.6
    category: addon
    notes: "仅供阅读"
`
	if _, err := Parse([]byte(withNotes)); err == nil {
		t.Fatal("notes 字段已删除，必须按未知字段拒绝")
	}
}

// TestLoadReturnsSharedImmutablePointer：所有调用方拿到的是同一个指针。
func TestLoadReturnsSharedImmutablePointer(t *testing.T) {
	a, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if a != b || a != MustLoad() {
		t.Fatal("Load 必须返回同一个缓存的 *BOM")
	}
}

// TestCategoryValid 与 CategoryNames 同源。
func TestCategoryValid(t *testing.T) {
	for _, c := range CategoryNames() {
		if !CategoryValid(c) {
			t.Errorf("CategoryValid(%q) 应为 true", c)
		}
	}
	for _, c := range []string{"", "Runtime", "images", "unknown"} {
		if CategoryValid(c) {
			t.Errorf("CategoryValid(%q) 应为 false", c)
		}
	}
}

// TestSourcePlaceholders 锁定 {kubernetes}/{release} 占位符的展开。
func TestSourcePlaceholders(t *testing.T) {
	doc := `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  x:
    version: v9.9.9
    category: runtime
    binaries: [x]
    source: https://example.invalid/{kubernetes}/{release}/{version}/{versiontrim}/{arch}/x
`
	b, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	src, err := b.SourceURL("x", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.invalid/v1.37.1/v1.37.1-kp.1/v9.9.9/9.9.9/amd64/x"; src != want {
		t.Fatalf("SourceURL = %s，期望 %s", src, want)
	}
}
