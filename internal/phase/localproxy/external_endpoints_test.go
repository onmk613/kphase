package localproxy_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/loadbalancer"
	localproxyphase "github.com/onmk613/kphase/internal/phase/localproxy"
)

// TestRunRemovesFilesWhenExternalEndpointsSet 断言切换到外部入口后 phase 会清理遗留文件。
func TestRunRemovesFilesWhenExternalEndpointsSet(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	configPath := loadbalancer.LocalProxyConfigPath(renderCtx(c))
	manifestPath := c.Paths.ManifestPath(constants.ComponentLocalProxy)
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("首次运行应写配置：%v", err)
	}
	c.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:6443"}
	if !p.Applies(c) {
		t.Fatal("设置 externalEndpoints 后 phase 仍需运行以清理遗留文件")
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("清理 Run: %v", err)
	}
	for _, path := range []string{configPath, manifestPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("关闭本地代理后应删除 %s：%v", path, err)
		}
	}
	done, err := p.Check(context.Background(), c)
	if err != nil || !done {
		t.Fatalf("清理后 Check 应为 done：done=%v err=%v", done, err)
	}
}

func TestExternalEndpointsSkipLocalProxy(t *testing.T) {
	doc := strings.Replace(clusterDoc([][2]string{{"m1", "10.0.0.1"}, {"m2", "10.0.0.2"}}),
		"controlPlane: {}", "controlPlane:\n  externalEndpoints: [vip.example.com:6443]", 1)
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(loadbalancer.LocalProxyConfigPath(c.RenderContext())); !os.IsNotExist(err) {
		t.Fatalf("设置 externalEndpoints 后不应写 haproxy 配置：%v", err)
	}
}
