package preflight

import (
	"context"
	"testing"
)

func TestHealthyNodePasses(t *testing.T) {
	pc := testContext(t)
	if err := healthyPhase(healthyFacts()).Run(context.Background(), pc); err != nil {
		t.Fatalf("健康节点不应失败: %v", err)
	}
}

func TestCheckAlwaysRunsAgain(t *testing.T) {
	pc := testContext(t)
	done, err := healthyPhase(healthyFacts()).Check(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("preflight 是闸门：每次都必须重新执行")
	}
}
