package hostinit

import (
	"context"
	"testing"

	"github.com/onmk613/kphase/internal/hostinit"
)

// TestVerifyDetectsManagedFileDrift 保护受管文件的内容漂移：
// Verify 必须复用 Apply 的读/算逻辑，不能因为只看 FilePayload.Content
// 就漏掉漂移。
func TestVerifyDetectsManagedFileDrift(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	steps, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	if err := hostinit.ApplyWithOptions(context.Background(), steps, ap, &hostinit.Journal{}, hostinit.ApplyOptions{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// 内存 fake 没有真实目录，目录步骤由生产路径的 os.Stat 校验；这里只验证
	// 文件/受管区块/sysctl 等可比较项。
	var comparable []hostinit.Step
	for _, st := range steps {
		if st.Kind != hostinit.KindDir {
			comparable = append(comparable, st)
		}
	}
	ok, err := hostinit.VerifyWithJournal(context.Background(), nil, comparable, ap, true)
	if err != nil || !ok {
		t.Fatalf("Apply 后 Verify(ok=%v err=%v)", ok, err)
	}
	modulesPath := pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")
	if _, ok := ap.files[modulesPath]; !ok {
		t.Fatal("计划里没有 modules-load.d 步骤")
	}
	ap.files[modulesPath] = []byte("# operator removed the managed modules\n")
	ok, err = hostinit.VerifyWithJournal(context.Background(), nil, comparable, ap, true)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if ok {
		t.Fatal("modules-load.d 漂移后 Verify 必须为 false")
	}
}
