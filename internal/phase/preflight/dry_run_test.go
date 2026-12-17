package preflight

import (
	"context"
	"os"
	"testing"
)

func TestDryRunDoesNotChangeHost(t *testing.T) {
	pc := testContext(t)
	pc.DryRun = true
	before, _ := os.ReadDir(pc.Paths.Kphase())
	if err := healthyPhase(healthyFacts()).Run(context.Background(), pc); err != nil {
		t.Fatalf("dry-run 预检不应失败: %v", err)
	}
	after, _ := os.ReadDir(pc.Paths.Kphase())
	if len(before) != len(after) {
		t.Fatal("dry-run 不应写任何文件")
	}
}
