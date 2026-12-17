package controlplane

import (
	"testing"
)

// TestComponentHealthUsesConfiguredAPIServerPort 固定 apiserver 健康探针端口
// 跟随 controlPlane.apiServer.port；0 回退默认 6443。
func TestComponentHealthUsesConfiguredAPIServerPort(t *testing.T) {
	if got := ComponentHealth(ComponentAPIServer, 16443).Address; got != "127.0.0.1:16443" {
		t.Fatalf("apiserver 健康地址 = %q, want 127.0.0.1:16443", got)
	}
	if got := ComponentHealth(ComponentAPIServer, 0).Address; got != "127.0.0.1:6443" {
		t.Fatalf("默认 apiserver 健康地址 = %q, want 127.0.0.1:6443", got)
	}
}
