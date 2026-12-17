package preflight

import (
	"context"
	"testing"
)

func TestFactsCollectionUsesCollector(t *testing.T) {
	pc := testContext(t)
	p := healthyPhase(healthyFacts())
	// 注入 Facts 时不调用 Collect；这里只是确认接口字段被尊重。
	if p.Facts == nil {
		t.Fatal("Facts 应可注入")
	}
	if _, err := p.collect(context.Background(), pc); err != nil {
		t.Fatalf("collect: %v", err)
	}
	// 没有注入时使用真实采集器（darwin 上部分信息缺失，但不应报错）。
	p2 := healthyPhase(nil)
	if _, err := p2.collect(context.Background(), pc); err != nil {
		t.Fatalf("真实采集不应报错: %v", err)
	}
}
