package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

func TestBinaryRestart(t *testing.T) {
	sys := &fakeSystemd{}
	r, _ := binaryRunner(t, sys, &fakeHealth{})
	ctx := context.Background()
	if err := r.Restart(ctx, ComponentControllerManager); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !strings.Contains(strings.Join(sys.calls, "|"), "restart kube-controller-manager.service") {
		t.Fatalf("Restart 必须重启 unit: %v", sys.calls)
	}
}

// TestBinaryRestartSkipsHealthWaitForComponentWithoutProbe 固定：kube-vip 这类
// 没有统一健康端点的组件在证书重签后只重启 unit，不能误等空地址并超时。
func TestBinaryRestartSkipsHealthWaitForComponentWithoutProbe(t *testing.T) {
	sys := &fakeSystemd{}
	r, _ := binaryRunner(t, sys, &fakeHealth{err: errors.New("health probe must not be called")})
	ctx := context.Background()
	if err := r.Restart(ctx, Component(constants.ComponentKubeVIP)); err != nil {
		t.Fatalf("Restart(kube-vip): %v", err)
	}
	if !strings.Contains(strings.Join(sys.calls, "|"), "restart kube-vip.service") {
		t.Fatalf("Restart 必须重启 kube-vip unit: %v", sys.calls)
	}
}
