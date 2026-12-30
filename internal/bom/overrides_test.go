package bom

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestParseComponentVersion(t *testing.T) {
	// 版本比较（Compare）已随死代码清理删除：它没有任何生产调用方。
	// 解析结果只用于确认版本字符串合法；kphase 不比较组件版本。前导 v 的
	// 规范化由 canonicalComponentVersion 在覆盖入口完成。
	cases := []struct {
		in   string
		want [3]int
	}{
		{"v1.14.6", [3]int{1, 14, 6}},
		{"2.8", [3]int{2, 8, 0}},
		{"3.10.2", [3]int{3, 10, 2}},
		{"v1.7.24", [3]int{1, 7, 24}},
		{"v1.2.3-rc.1+build", [3]int{1, 2, 3}},
	}
	for _, tc := range cases {
		got, err := ParseComponentVersion(tc.in)
		if err != nil {
			t.Fatalf("ParseComponentVersion(%q): %v", tc.in, err)
		}
		if [3]int{got.Major, got.Minor, got.Patch} != tc.want {
			t.Errorf("ParseComponentVersion(%q) = %d.%d.%d, want %v",
				tc.in, got.Major, got.Minor, got.Patch, tc.want)
		}
	}
	for _, bad := range []string{"", "v", "v1.x", "v1..2", "v1.2.3.4", "latest", "v1.2.3.4.5"} {
		if _, err := ParseComponentVersion(bad); err == nil {
			t.Errorf("ParseComponentVersion(%q) succeeded, want error", bad)
		}
	}
}

// isOverridden 报告 WithVersionOverrides 是否真的产生了新对象：
// BOM.Overrides 字段已删除（生产没有读者），"是否记录了覆盖"现在由
// "返回的是不是入参本身"体现——没有实际改动时返回入参本身。
func isOverridden(effective, base *BOM) bool {
	return effective != base
}

func TestWithVersionOverrides(t *testing.T) {
	base := MustLoad()
	baseCoreDNS := base.ComponentVersion("coredns")
	effective, warnings, err := base.WithVersionOverrides(map[string]string{
		"coredns":    "v1.14.7",
		"containerd": "v2.4.3",
	})
	if err != nil {
		t.Fatalf("WithVersionOverrides: %v", err)
	}
	if got := effective.ComponentVersion("coredns"); got != "v1.14.7" {
		t.Fatalf("coredns version = %s", got)
	}
	if got := effective.ComponentVersion("containerd"); got != "v2.4.3" {
		t.Fatalf("containerd version = %s", got)
	}
	if !isOverridden(effective, base) {
		t.Fatal("非默认版本应返回新对象")
	}
	if len(warnings) < 2 {
		t.Fatalf("expected at least two warnings, got %v", warnings)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "non-default version") {
		t.Fatalf("warnings do not mention non-default version: %v", warnings)
	}
	// base 不能被修改。
	if base.ComponentVersion("coredns") != baseCoreDNS {
		t.Fatalf("base BOM was mutated: %s", base.ComponentVersion("coredns"))
	}
}

func TestWithVersionOverridesRejects(t *testing.T) {
	base := MustLoad()
	cases := map[string]map[string]string{
		"k8s partial group": {"kube-apiserver": "v1.37.2"},
		"kphase":            {"kphase": "v1.37.4-kp.2"},
		"unknown":           {"not-a-component": "v1.0.0"},
		"empty version":     {"coredns": " "},
		"double v":          {"coredns": "vv1.14.7"},
	}
	for name, overrides := range cases {
		if _, _, err := base.WithVersionOverrides(overrides); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// k8sGroup 返回把全部 k8s 组件固定到 version 的覆盖集合。
func k8sGroup(t *testing.T, b *BOM, version string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range b.kubernetesComponentNames() {
		out[name] = version
	}
	if len(out) == 0 {
		t.Fatal("BOM 里没有 k8s 组件")
	}
	return out
}

func TestWithVersionOverridesKubernetesPatch(t *testing.T) {
	base := MustLoad()
	cur, err := ParseComponentVersion(base.Kubernetes)
	if err != nil {
		t.Fatalf("parse kubernetes: %v", err)
	}
	next := fmt.Sprintf("v%d.%d.%d", cur.Major, cur.Minor, cur.Patch+1)

	effective, warnings, err := base.WithVersionOverrides(k8sGroup(t, base, next))
	if err != nil {
		t.Fatalf("整组固定 k8s patch: %v", err)
	}
	if !isOverridden(effective, base) {
		t.Fatal("整组固定到新版本应返回新对象")
	}
	for _, name := range base.kubernetesComponentNames() {
		if got := effective.ComponentVersion(name); got != next {
			t.Errorf("%s version = %s, want %s", name, got, next)
		}
	}
	if effective.Kubernetes != next {
		t.Errorf("kubernetes = %s, want %s", effective.Kubernetes, next)
	}
	baseRel := mustRelease(t, base.Release)
	wantRelease := next + "-kp." + strconv.Itoa(baseRel.Patch) + "." + strconv.Itoa(baseRel.Revision)
	if effective.Release != wantRelease {
		t.Errorf("release = %s, want %s", effective.Release, wantRelease)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, "\n"), "pinned as a group") {
		t.Fatalf("缺少整组固定的告警: %v", warnings)
	}
	// 基线不能被改写。
	if base.Kubernetes != cur.Raw {
		t.Fatalf("base kubernetes was mutated: %s", base.Kubernetes)
	}
	if base.ComponentVersion("kube-apiserver") != cur.Raw {
		t.Fatalf("base kube-apiserver was mutated: %s", base.ComponentVersion("kube-apiserver"))
	}
}

func TestWithVersionOverridesKubernetesAllowsAnyVersion(t *testing.T) {
	base := MustLoad()
	cur, err := ParseComponentVersion(base.Kubernetes)
	if err != nil {
		t.Fatalf("parse kubernetes: %v", err)
	}
	crossMinor := fmt.Sprintf("v%d.%d.0", cur.Major, cur.Minor+1)
	effective, warnings, err := base.WithVersionOverrides(k8sGroup(t, base, crossMinor))
	if err != nil {
		t.Fatalf("跨小版本应只告警、不拒绝: %v", err)
	}
	if effective.Kubernetes != crossMinor {
		t.Fatalf("kubernetes = %s, want %s", effective.Kubernetes, crossMinor)
	}
	if len(warnings) == 0 {
		t.Fatal("非默认 Kubernetes 版本应告警")
	}

	// 组内不一致仍然拒绝：这不是版本范围限制，而是防止控制面版本漂移。
	group := k8sGroup(t, base, crossMinor)
	group["kubelet"] = base.Kubernetes
	if _, _, err := base.WithVersionOverrides(group); err == nil {
		t.Fatal("组内不一致应拒绝")
	}
}

func TestWithVersionOverridesKubernetesEqualToDefault(t *testing.T) {
	base := MustLoad()
	effective, warnings, err := base.WithVersionOverrides(k8sGroup(t, base, base.Kubernetes))
	if err != nil {
		t.Fatalf("与基线相同的整组固定: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("与基线相同不应告警: %v", warnings)
	}
	if effective.Release != base.Release || effective.Kubernetes != base.Kubernetes {
		t.Fatalf("release/kubernetes 不应被改写: %s / %s", effective.Release, effective.Kubernetes)
	}
	if isOverridden(effective, base) {
		t.Fatal("与基线相同不应产生新对象")
	}
	// 非 k8s 覆盖 + 与基线相同的 k8s 整组：只因非 k8s 覆盖产生新对象。
	mixed, _, err := base.WithVersionOverrides(map[string]string{"coredns": "v1.14.7"})
	if err != nil {
		t.Fatal(err)
	}
	k8sPins := k8sGroup(t, base, base.Kubernetes)
	k8sPins["coredns"] = "v1.14.7"
	mixed2, _, err := base.WithVersionOverrides(k8sPins)
	if err != nil {
		t.Fatal(err)
	}
	if !isOverridden(mixed, base) || !isOverridden(mixed2, base) || mixed2.Release != base.Release {
		t.Fatalf("混合覆盖应只应用非 k8s 改动: mixed2=%+v", mixed2)
	}
}

func mustRelease(t *testing.T, s string) Release {
	t.Helper()
	r, err := ParseRelease(s)
	if err != nil {
		t.Fatalf("parse release %q: %v", s, err)
	}
	return r
}

func TestWithVersionOverridesEqualToDefault(t *testing.T) {
	base := MustLoad()
	effective, warnings, err := base.WithVersionOverrides(map[string]string{
		"coredns": base.ComponentVersion("coredns"),
	})
	if err != nil {
		t.Fatalf("equal override: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("equal override should not warn: %v", warnings)
	}
	if isOverridden(effective, base) {
		t.Fatal("equal version should not be treated as an override")
	}
}

func TestWithVersionOverridesAcceptsBelowOldFloor(t *testing.T) {
	base := MustLoad()
	effective, warnings, err := base.WithVersionOverrides(map[string]string{"coredns": "v1.10.0"})
	if err != nil {
		t.Fatalf("任意版本都应允许: %v", err)
	}
	if got := effective.ComponentVersion("coredns"); got != "v1.10.0" {
		t.Fatalf("coredns = %s, want v1.10.0", got)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, "\n"), "non-default version") {
		t.Fatalf("非默认版本应告警: %v", warnings)
	}
}

func TestWithVersionOverridesNormalizesLeadingV(t *testing.T) {
	base := MustLoad()
	effective, _, err := base.WithVersionOverrides(map[string]string{
		"coredns":    "1.14.7",
		"pause":      "v3.10.3",
		"containerd": "2.4.3",
	})
	if err != nil {
		t.Fatalf("带/不带 v 的版本都应接受: %v", err)
	}
	for name, want := range map[string]string{
		"coredns": "v1.14.7", "pause": "3.10.3", "containerd": "v2.4.3",
	} {
		if got := effective.ComponentVersion(name); got != want {
			t.Errorf("%s version = %q, want canonical %q", name, got, want)
		}
	}
	if img, err := effective.Image("pause"); err != nil || !strings.HasSuffix(img.Reference(), ":3.10.3") {
		t.Fatalf("pause image 未使用规范化的无 v 版本: img=%q err=%v", img.Reference(), err)
	}
	if url, err := effective.SourceURL("containerd", "amd64"); err != nil ||
		!strings.Contains(url, "/download/v2.4.3/containerd-2.4.3-linux-amd64.tar.gz") {
		t.Fatalf("containerd source 未使用规范化的 v 版本: url=%q err=%v", url, err)
	}

	// 省略 v 的写法与默认版本等价时，不应产生覆盖或告警。
	effective, warnings, err := base.WithVersionOverrides(map[string]string{
		"coredns": "1.14.6",
	})
	if err != nil {
		t.Fatal(err)
	}
	if isOverridden(effective, base) || len(warnings) != 0 {
		t.Fatalf("仅省略 v 的同版本输入不应产生覆盖: warnings=%v", warnings)
	}
}

func TestWithVersionOverridesKubernetesAcceptsMissingV(t *testing.T) {
	base := MustLoad()
	cur, err := ParseComponentVersion(base.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	next := fmt.Sprintf("%d.%d.%d", cur.Major, cur.Minor, cur.Patch+1)
	effective, _, err := base.WithVersionOverrides(k8sGroup(t, base, next))
	if err != nil {
		t.Fatalf("kubernetesVersion 不带 v 也应接受: %v", err)
	}
	if want := "v" + next; effective.Kubernetes != want {
		t.Fatalf("kubernetes = %q, want canonical %q", effective.Kubernetes, want)
	}
	for _, name := range base.kubernetesComponentNames() {
		if got := effective.ComponentVersion(name); got != "v"+next {
			t.Errorf("%s version = %q, want v%s", name, got, next)
		}
	}
}
