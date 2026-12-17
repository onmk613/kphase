package controlplane

import (
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

func TestNewRunnerRequiresServiceManager(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	opts := Options{Paths: paths, Health: &fakeHealth{}}
	if _, err := NewRunner(opts, nil); err == nil {
		t.Fatal("缺少 systemd 必须报错")
	}
	r, err := NewRunner(opts, &fakeSystemd{})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if r == nil {
		t.Fatal("NewRunner returned nil")
	}
}

// TestNewSystemdRunner：phase 与 certs 共用的生产构造函数返回 systemd runner，
// 并且健康探针跟随 apiserver 端口。
func TestNewSystemdRunner(t *testing.T) {
	r, err := NewSystemdRunner(SystemdRunnerOptions{
		Paths: constants.Paths{Root: t.TempDir()}, APIServerPort: 16443,
	})
	if err != nil {
		t.Fatalf("NewSystemdRunner: %v", err)
	}
	if r == nil {
		t.Fatal("NewSystemdRunner returned nil")
	}
	br, ok := r.(*BinaryRunner)
	if !ok {
		t.Fatalf("期望 *BinaryRunner，实际 %T", r)
	}
	if got := defaultHealth(ComponentAPIServer, br.opts.APIServerPort).Address; got != "127.0.0.1:16443" {
		t.Fatalf("apiserver 健康地址 = %q, want 127.0.0.1:16443", got)
	}
}
