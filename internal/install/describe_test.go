package install

import (
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

func TestPlanDescribeWrapsLongSections(t *testing.T) {
	plan := Plan{
		NodeName: "m1",
		Address:  "192.0.2.11",
		Roles:    []clusterconfig.Role{clusterconfig.RoleMaster},
		Action:   ActionSync,
		Phases: []string{
			"preflight", "host-init", "runtime", "pki", "etcd",
			"control-plane", "kubeconfig", "cluster-init", "network", "addon",
		},
		Reasons:  []string{"idempotently repair the installed node via kphase node repair while preserving every local identity field"},
		Warnings: []string{"this is a deliberately long warning that must wrap under its bullet instead of running across the whole terminal"},
	}
	got := plan.DescribeAt(60)
	if !strings.Contains(got, "Plan: repair on m1 (192.0.2.11), roles master") {
		t.Fatalf("计划标题应使用 repair 与角色摘要:\n%s", got)
	}
	if !strings.Contains(got, "Phase order:") {
		t.Fatalf("计划缺少 Phase order 分区:\n%s", got)
	}
	if !strings.Contains(got, "Reasons:") || !strings.Contains(got, "Warnings:") {
		t.Fatalf("计划缺少说明/警告分区:\n%s", got)
	}
	for i, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if w := stringsx.DisplayWidth(line); w > 60 {
			t.Fatalf("第 %d 行宽度 %d 超过 60: %q\n%s", i+1, w, line, got)
		}
	}
	flat := strings.Join(strings.Fields(got), " ")
	for _, want := range []string{
		"preflight → host-init → runtime",
		"preserving every local identity field",
		"running across the whole terminal",
	} {
		if !strings.Contains(flat, want) {
			t.Fatalf("折行不应丢字，缺少 %q:\n%s", want, flat)
		}
	}
}

func TestPlanDescribeHandlesMissingReasonsAndPhases(t *testing.T) {
	plan := Plan{NodeName: "w1", Address: "192.0.2.21", Action: ActionJoin}
	got := plan.DescribeAt(80)
	if !strings.Contains(got, "roles unknown") || !strings.Contains(got, "Phase order: none") {
		t.Fatalf("空角色/空 phase 应有明确占位:\n%s", got)
	}
	if strings.Contains(got, "Reasons:") || strings.Contains(got, "Warnings:") {
		t.Fatalf("空分区不应打印标题:\n%s", got)
	}
}
