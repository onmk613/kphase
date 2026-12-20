package hostinit

import (
	"context"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
)

// TestEveryPathPayloadIsRelocatedUnderRoot 保证测试根演练绝不碰真实主机。
func TestEveryPathPayloadIsRelocatedUnderRoot(t *testing.T) {
	pc := testContext(t)
	p := &Phase{}
	steps, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		t.Fatal("计划为空")
	}
	for _, st := range steps {
		for _, path := range stepPaths(st) {
			if path == "" {
				continue
			}
			if !strings.HasPrefix(path, pc.Paths.Root) {
				t.Errorf("步骤 %s 的路径 %q 未重定位到 %s", st.ID, path, pc.Paths.Root)
			}
		}
	}
	// 生产环境（无 root）必须保持真实路径。
	prod := testContext(t)
	prod.Paths = constants.Paths{}
	steps, err = p.steps(context.Background(), prod)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range steps {
		if p, ok := st.Payload.(hostinit.FilePayload); ok && p.Path == "/etc/modules-load.d/kphase.conf" {
			found = true
		}
	}
	if !found {
		t.Error("生产环境应使用真实 /etc/hosts 路径")
	}
}

func TestRunRefusesPathPrefixWithRealApplier(t *testing.T) {
	pc := testContext(t)
	err := (&Phase{}).Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "path prefix") {
		t.Fatalf("真实 applier + 路径前缀必须拒绝执行: %v", err)
	}
}

// TestRelocateKphaseDirsToCustomDataDir 固定 --data-dir 下 host-init 不会去创建默认根目录。
func TestRelocateKphaseDirsToCustomDataDir(t *testing.T) {
	c := &phase.Context{Paths: constants.Paths{Root: ""}.WithKphaseDir("/srv/kphase")}
	steps := []hostinit.Step{{
		ID: "dir-artifacts", Kind: hostinit.KindDir,
		Payload: hostinit.DirPayload{Path: constants.ArtifactsDir, Mode: 0o755},
	}}
	got := relocate(c, steps)
	p, ok := got[0].Payload.(hostinit.DirPayload)
	if !ok {
		t.Fatalf("payload 类型 = %T", got[0].Payload)
	}
	if p.Path != "/srv/kphase/artifacts" {
		t.Fatalf("自定义 data-dir 下目录 = %q", p.Path)
	}
}
