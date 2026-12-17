package localproxy_test

import (
	"context"
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/loadbalancer"
	localproxyphase "github.com/onmk613/kphase/internal/phase/localproxy"
)

// TestAppliesOnlyOnWorkers 断言 ：master 不需要本地代理。
func TestAppliesOnlyOnWorkers(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}, {"m2", "10.0.0.2"}})
	p := &localproxyphase.Phase{}
	if !p.Applies(testContext(t, doc, "w1")) {
		t.Error("worker 上本地代理应当适用")
	}
	if p.Applies(testContext(t, doc, "m1")) {
		t.Error("master 上本地代理不适用（直连本机 apiserver）")
	}
}

// TestRunOnMasterIsANoop 断言 master 上 Run 不落盘任何文件。
func TestRunOnMasterIsANoop(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "m1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(loadbalancer.LocalProxyConfigPath(renderCtx(c))); !os.IsNotExist(err) {
		t.Errorf("master 上不应写 haproxy 配置：%v", err)
	}
}
