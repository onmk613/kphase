package clusterinit

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/constants"
)

func TestRunCreatesResources(t *testing.T) {
	_, pc := testContext(t, "m1")
	client := fake.NewSimpleClientset()
	p := &Phase{Client: client}
	ctx := context.Background()

	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("空集群不应报告完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err = p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("Run 后 Check(done=%v err=%v)", done, err)
	}
	// 集群状态必须存在。
	if _, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, constants.ClusterStateName, metav1.GetOptions{}); err != nil {
		t.Fatalf("kphase-cluster 未写入: %v", err)
	}
	// 幂等：再跑一次不应报错。
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("重复 Run 必须幂等: %v", err)
	}
}
