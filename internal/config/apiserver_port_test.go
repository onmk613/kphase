package config

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

// TestAPIServerPortDefaultsAndOverrides 固定 apiServer.port 的默认值与覆盖行为。
func TestAPIServerPortDefaultsAndOverrides(t *testing.T) {
	c := DefaultCluster()
	if got := c.APIServerPort(); got != constants.APIServerPort {
		t.Fatalf("默认 apiserver 端口 = %d, want %d", got, constants.APIServerPort)
	}
	if c.ControlPlane.APIServer.Port != constants.APIServerPort {
		t.Fatalf("SetDefaults 后 port 应展开为 %d，实际 %d", constants.APIServerPort, c.ControlPlane.APIServer.Port)
	}

	c.ControlPlane.APIServer.Port = 7443
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("合法端口被拒绝: %v", err)
	}
	if got := c.APIServerPort(); got != 7443 {
		t.Fatalf("APIServerPort = %d, want 7443", got)
	}

	var nilCluster *Cluster
	if got := nilCluster.APIServerPort(); got != constants.APIServerPort {
		t.Fatalf("nil 集群应回退默认端口，got %d", got)
	}
}

// TestValidateAPIServerPortRange 覆盖端口范围与固定组件端口冲突。
func TestValidateAPIServerPortRange(t *testing.T) {
	for _, port := range []int{-1, 0, 443, 70000} {
		c := DefaultCluster()
		c.ControlPlane.APIServer.Port = port
		if err := Validate(c).Err(); err == nil || !strings.Contains(err.Error(), "port") {
			t.Errorf("端口 %d 必须被拒绝，got %v", port, err)
		}
	}
	for _, port := range []int{
		constants.EtcdClientPort,
		constants.KubeletPort,
		constants.ControllerManagerPort,
		constants.SchedulerPort,
		constants.KubeProxyMetricsPort,
		constants.LocalProxyStatsPort,
	} {
		c := DefaultCluster()
		c.ControlPlane.APIServer.Port = port
		if err := Validate(c).Err(); err == nil {
			t.Errorf("与固定组件冲突的端口 %d 必须被拒绝", port)
		}
	}
	c := DefaultCluster()
	c.ControlPlane.APIServer.Port = 7443
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("7443 应可用: %v", err)
	}
}

// TestExternalEndpointsUsesConfiguredPort 固定“不带端口时按配置端口补齐”的 warning。
func TestExternalEndpointsUsesConfiguredPort(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.APIServer.Port = 7443
	c.ControlPlane.ExternalEndpoints = []string{"vip.example.com"}
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("合法 endpoint 被拒绝: %v", err)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, "7443 is assumed") {
		t.Fatalf("warning 应使用配置端口 7443，实际 %q", joined)
	}
}
