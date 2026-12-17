package markcontrolplane

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestRunReconcilesTaints 固定 taint 热更新：同 key+effect 改值走 Node API，
// 非 kphase 管理的 taint 保持不变；配置里删除 taint 不会主动移除。
func TestRunReconcilesTaints(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "w1", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleWorker},
			Taints: []string{"dedicated=infra:NoSchedule"}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("w1")
	client := fake.NewSimpleClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "w1"},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: "cloud", Value: "provider", Effect: corev1.TaintEffectNoExecute},
		}},
	})
	pc := &phase.Context{Cluster: cluster, Host: host, Client: client, Report: output.Discard()}
	p := &Phase{Client: client, Sleep: func(time.Duration) {}}

	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	node, _ := client.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if !hasTaint(node.Spec.Taints, corev1.Taint{Key: "dedicated", Value: "infra", Effect: corev1.TaintEffectNoSchedule}) {
		t.Fatalf("desired taint 未写入: %v", node.Spec.Taints)
	}
	if !hasTaint(node.Spec.Taints, corev1.Taint{Key: "cloud", Value: "provider", Effect: corev1.TaintEffectNoExecute}) {
		t.Fatalf("非受管 taint 被误删: %v", node.Spec.Taints)
	}

	host.Taints = []string{"dedicated=gpu:NoSchedule"}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	node, _ = client.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if !hasTaint(node.Spec.Taints, corev1.Taint{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule}) {
		t.Fatalf("taint 值未更新: %v", node.Spec.Taints)
	}
	if hasTaint(node.Spec.Taints, corev1.Taint{Key: "dedicated", Value: "infra", Effect: corev1.TaintEffectNoSchedule}) {
		t.Fatalf("旧 taint 值未替换: %v", node.Spec.Taints)
	}

	host.Taints = nil
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("third Run: %v", err)
	}
	node, _ = client.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if !hasTaint(node.Spec.Taints, corev1.Taint{Key: "dedicated", Value: "gpu", Effect: corev1.TaintEffectNoSchedule}) {
		t.Fatalf("配置删除后 taint 不应被主动移除: %v", node.Spec.Taints)
	}
	if !hasTaint(node.Spec.Taints, corev1.Taint{Key: "cloud", Value: "provider", Effect: corev1.TaintEffectNoExecute}) {
		t.Fatalf("非受管 taint 被误删: %v", node.Spec.Taints)
	}
}

func TestRejectsInvalidTaintEffect(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "w1", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}, Taints: []string{"bad:Sometimes"}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("w1")
	pc := &phase.Context{Cluster: cluster, Host: host, Client: fake.NewSimpleClientset(), Report: output.Discard()}
	err := (&Phase{Client: pc.Client, Sleep: func(time.Duration) {}}).Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "taint effect") {
		t.Fatalf("非法 effect 应报错，实际 %v", err)
	}
}
