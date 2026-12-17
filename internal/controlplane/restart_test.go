package controlplane

import (
	"context"
	"strings"
	"testing"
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
