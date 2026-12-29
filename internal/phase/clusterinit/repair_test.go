package clusterinit

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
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

// TestRepairRestoresDeletedClusterInfoClusterID 守住不可变身份键：已安装 master
// 的 repair 之前只在 init 节点渲染 clusterID，因此它被删后 Check 仍判定完成，
// 后续 join 会在 discovery 处失败。现在 repair 必须把它纳入 desired 并写回，
// 同时保留 token create 的逐令牌 JWS。
func TestRepairRestoresDeletedClusterInfoClusterID(t *testing.T) {
	_, pc := testContext(t, "m2") // 非 init 的 master
	pc.JoinSecret = nil
	pc.IsInitNode = false
	client := fake.NewSimpleClientset()
	p := &Phase{Client: client}
	ctx := context.Background()

	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDJWSPrefix+"abcdef"] = "id-sig"
	cm.Data[tokenapi.JWSSignatureKeyPrefix+"abcdef"] = "kc-sig"
	delete(cm.Data, discovery.ClusterIDKey)
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("cluster-info.clusterID 被删后 repair Check 不应报告完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("repair Run: %v", err)
	}
	restored, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Data[discovery.ClusterIDKey]; got != pc.ClusterID {
		t.Fatalf("repair 未恢复 cluster-info.clusterID: got %q, want %q", got, pc.ClusterID)
	}
	for _, key := range []string{discovery.ClusterIDJWSPrefix + "abcdef", tokenapi.JWSSignatureKeyPrefix + "abcdef"} {
		if restored.Data[key] == "" {
			t.Fatalf("repair 丢失了动态 JWS 键 %s: %v", key, restored.Data)
		}
	}
	done, err = p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("恢复后 Check(done=%v err=%v)", done, err)
	}
}

// TestRepairRejectsConflictingClusterInfoClusterID 确认 repair 不会把
// cluster-info 中与 node.yaml 不一致的身份悄悄改成本机值。
func TestRepairRejectsConflictingClusterInfoClusterID(t *testing.T) {
	_, pc := testContext(t, "m2")
	pc.JoinSecret = nil
	pc.IsInitNode = false
	client := fake.NewSimpleClientset()
	p := &Phase{Client: client}
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDKey] = "cid-other"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	done, err := p.Check(ctx, pc)
	if err == nil || done {
		t.Fatalf("clusterID 不一致时 Check 必须报错，实际 done=%v err=%v", done, err)
	}
	if err := p.Run(ctx, pc); err == nil {
		t.Fatal("clusterID 不一致时 repair 必须拒绝覆盖")
	}
	live, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := live.Data[discovery.ClusterIDKey]; got != "cid-other" {
		t.Fatalf("不一致的 clusterID 被静默覆盖: got %q, want cid-other", got)
	}
}
