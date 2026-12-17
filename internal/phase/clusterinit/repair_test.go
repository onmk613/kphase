package clusterinit

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/constants"
)

// TestRepairHealsMissingClusterObjects 守住 node repair 的承诺：
// 半装 master 上缺 RBAC/命名空间时，repair 必须能把它们补回来。
// 该路径之所以可达，是因为 Applies 覆盖了"已安装 master"（只认 init 节点时
// 这一项在 repair 里永远是空操作）。
func TestRepairHealsMissingClusterObjects(t *testing.T) {
	_, pc := testContext(t, "m2") // 非 init 的 master
	// 模拟 node repair：没有 join 材料。
	pc.JoinSecret = nil
	pc.IsInitNode = false

	client := fake.NewSimpleClientset()
	p := &Phase{Client: client}
	ctx := context.Background()

	if !p.Applies(pc) {
		t.Fatal("已安装 master 在 repair 时必须适用 cluster-init")
	}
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
	if err != nil {
		t.Fatalf("Check after Run: %v", err)
	}
	if !done {
		t.Fatal("Run 之后 Check 必须报告完成（repair 能补回集群级对象）")
	}
	// repair 不应碰引导令牌：没有 join 材料时不该建出任何 bootstrap-token Secret。
	list, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range list.Items {
		if strings.HasPrefix(sec.Name, "bootstrap-token-") {
			t.Fatalf("repair 不应创建引导令牌 Secret：%s", sec.Name)
		}
	}
}
