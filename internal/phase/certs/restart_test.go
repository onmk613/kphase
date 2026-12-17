package certs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestPendingRestartIsRetried 固定“证书已换、组件未重启”的恢复路径：
// 重启失败后 marker 必须保留，下一次 Check 触发 Run 重试，而不是因为证书
// 已经匹配新 SAN 而永久跳过。
func TestPendingRestartIsRetried(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	restarter := &recordingRestarter{err: errors.New("systemctl restart 失败")}
	p := newTestPhase(func(_ context.Context, _ *phase.Context, components map[string]bool) error {
		return restarter.Restart(context.Background(), sortedNames(components))
	})
	if err := p.Run(context.Background(), c); err == nil {
		t.Fatal("重启失败时 Run 必须返回错误")
	}
	pendingComponents(t, c, true)
	// 标记落在 phase 包约定的位置：<state>/restart-certs.json。
	if _, err := os.Stat(filepath.Join(c.Paths.State(), "restart-certs.json")); err != nil {
		t.Fatalf("待重启标记文件位置错误: %v", err)
	}
	if done, err := p.Check(context.Background(), c); err != nil || done {
		t.Fatalf("有 pending restart 时 Check = (%v,%v)，期望 false", done, err)
	}

	restarter.err = nil
	restarter.calls = 0
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("retry Run: %v", err)
	}
	if restarter.calls == 0 {
		t.Fatal("retry Run 必须再次调用 Restarter")
	}
	pendingComponents(t, c, false)
}

// TestCorruptRestartMarkerDoesNotWedgePhase 固定：标记文件损坏不能让 phase
// 永久卡在“未收敛”——Check 视为未完成，Run 清掉坏文件并正常收敛。
func TestCorruptRestartMarkerDoesNotWedgePhase(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	marker := filepath.Join(c.Paths.State(), "restart-certs.json")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(context.Background(), c); err != nil || done {
		t.Fatalf("标记损坏时 Check = (%v,%v)，期望 (false,nil)", done, err)
	}
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run 应清理损坏标记并收敛: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("损坏标记应被清理: %v", err)
	}
	if done, err := (&Phase{}).Check(context.Background(), c); err != nil || !done {
		t.Fatalf("清理后 Check = (%v,%v)，期望 (true,nil)", done, err)
	}
}
