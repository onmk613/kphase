package addon

import (
	"context"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestDescribeDryRunIsReadOnly：dry-run 预览只读——不写、不删集群对象，
// 但会列出将要应用的对象（含原因）。
func TestDescribeDryRunIsReadOnly(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	comp := compOf("coredns", objOf("Deployment", constants.KubeSystemNamespace, "coredns", testDeployment("coredns")))
	p := testPhase(client, comp)
	pc := &phase.Context{Report: output.Discard()}

	lines, err := p.DescribeDryRun(ctx, pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "will apply addon coredns") || !strings.Contains(joined, "not found") {
		t.Fatalf("预览应列出将应用的对象及原因：%v", lines)
	}
	for _, a := range client.Actions() {
		if v := a.GetVerb(); v == "create" || v == "update" || v == "delete" {
			t.Fatalf("dry-run 预览不应有任何写操作：%v", client.Actions())
		}
	}

	// 已应用且一致：预览说明已是最新。
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lines, err = p.DescribeDryRun(ctx, pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "up to date") {
		t.Fatalf("已应用后预览应说明已是最新：%v", lines)
	}
}
