package localproxy_test

import (
	"context"
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/loadbalancer"
	localproxyphase "github.com/onmk613/kphase/internal/phase/localproxy"
)

// TestDescribeDryRunIsReadOnly 断言 dry-run 预览不落盘。
func TestDescribeDryRunIsReadOnly(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	lines, err := p.DescribeDryRun(context.Background(), c)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("预览应列出将要写入的文件")
	}
	if _, err := os.Stat(loadbalancer.LocalProxyConfigPath(renderCtx(c))); !os.IsNotExist(err) {
		t.Errorf("dry-run 预览不应写 haproxy 配置：%v", err)
	}
}
