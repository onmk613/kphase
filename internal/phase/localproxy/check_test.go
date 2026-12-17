package localproxy_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/loadbalancer"
	localproxyphase "github.com/onmk613/kphase/internal/phase/localproxy"
)

// TestCheckComparesBackendsAndHealth 断言 Check 比对后端列表，并在文件一致时
// 仍探测一次 /stats（诊断）。
func TestCheckComparesBackendsAndHealth(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}, {"m2", "10.0.0.2"}})
	c := testContext(t, doc, "w1")
	http := &fakeHTTP{status: 200}
	p := &localproxyphase.Phase{HTTP: http}

	// 还没落盘：Check 应当返回 false，且不去探测健康（先行短路）。
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Error("未落盘时 Check 应当返回 false")
	}
	if len(http.urls) != 0 {
		t.Errorf("文件不一致时不应探测健康端点：%v", http.urls)
	}

	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err = p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Error("落盘且健康时 Check 应当返回 true")
	}
	containsAny(t, http.urls, "/stats")
}

// TestCheckDetectsBackendDrift 断言后端列表与 desired 不一致时 Check 返回 false。
func TestCheckDetectsBackendDrift(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	http := &fakeHTTP{status: 200}
	p := &localproxyphase.Phase{HTTP: http}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 手工把配置里的后端改掉（模拟"master 列表变了但本机还没同步"）。
	configPath := loadbalancer.LocalProxyConfigPath(renderCtx(c))
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(content), "server m1 10.0.0.1:6443 check", "server m1 10.9.9.9:6443 check", 1)
	if err := os.WriteFile(configPath, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Error("后端列表漂移时 Check 应当返回 false")
	}
}

// TestCheckDoesNotRequireHaproxyUp 断言 /stats 不可达不再是完成判据：haproxy 由
// kubelet 拉起，而本 phase 先于 kubelet 执行，首次安装时它必然还没起来。
func TestCheckDoesNotRequireHaproxyUp(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{HTTP: &fakeHTTP{status: 503}}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Error("配置已落盘即应报告完成；haproxy 未就绪由 kubelet phase 等待")
	}
	containsAny(t, p.HTTP.(*fakeHTTP).urls, "/stats")
}
