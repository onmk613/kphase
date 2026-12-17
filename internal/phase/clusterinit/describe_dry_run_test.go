package clusterinit

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDescribeDryRunCreatesNothing(t *testing.T) {
	_, pc := testContext(t, "m1")
	client := fake.NewSimpleClientset()
	p := &Phase{Client: client}
	lines, err := p.DescribeDryRun(context.Background(), pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("预览应列出集群级对象")
	}
	for _, a := range client.Actions() {
		if v := a.GetVerb(); v == "create" || v == "update" || v == "delete" {
			t.Fatalf("dry-run 预览不得有任何写操作：%v", client.Actions())
		}
	}
	if _, err := client.RbacV1().ClusterRoleBindings().Get(context.Background(), "kphase:cluster-admins", metav1.GetOptions{}); err == nil {
		t.Fatal("dry-run 预览不得创建任何对象")
	}
}
