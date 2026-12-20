package network_test

import (
	"context"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
)

// TestDescribeDryRunDoesNotTouchHost 断言 dry-run 预览不落盘、也不写集群对象。
func TestDescribeDryRunDoesNotTouchHost(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	client := fake.NewSimpleClientset()
	p := &networkphase.Phase{Client: client}
	lines, err := p.DescribeDryRun(context.Background(), c)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "will apply cluster object") {
		t.Fatalf("预览应列出集群对象：%v", lines)
	}
	if !strings.Contains(joined, "managed by the network plugin") {
		t.Fatalf("预览应说明 CNI 由插件维护：%v", lines)
	}
	assertNoCNIFile(t, c)
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "update" || a.GetVerb() == "delete" {
			t.Errorf("dry-run 预览不应写集群对象：%s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}
