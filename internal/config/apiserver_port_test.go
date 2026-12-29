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

// TestEndpointRequiresExplicitPort 固定入口必须写全 https://host:port。
func TestEndpointRequiresExplicitPort(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.APIServer.Port = 7443
	c.ControlPlane.Endpoint = "https://vip.example.com"
	res := Validate(c)
	if err := res.Err(); err == nil || !strings.Contains(err.Error(), "explicit port") {
		t.Fatalf("缺少端口的 endpoint 必须被拒绝，got %v", err)
	}
	c.ControlPlane.Endpoint = "https://vip.example.com:7443"
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("合法 endpoint 被拒绝: %v", err)
	}
}
