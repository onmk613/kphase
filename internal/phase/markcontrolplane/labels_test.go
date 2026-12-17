package markcontrolplane

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestRunAddsEmptyValuedControlPlaneLabel 覆盖真机踩到的坑：控制面标签的值是空串，
// 而 Go 的 map 对不存在的 key 也返回 ""。只比值（`node.Labels[k] != v`）会把
// "标签缺失"当成"已是最新"，于是 Run 从不调用 Update，节点永远没有
// node-role.kubernetes.io/control-plane（kubectl 的 ROLES 一直是 <none>，
// e2e 的 nodes-ready 也会因此失败）。
func TestRunAddsEmptyValuedControlPlaneLabel(t *testing.T) {
	p, pc, client := testPhase(t)

	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	node, err := client.CoreV1().Nodes().Get(context.Background(), "m1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := node.Labels[constants.LabelControlPlane]; !ok {
		t.Fatalf("Run 之后必须带上 %s 标签，实际 labels=%v", constants.LabelControlPlane, node.Labels)
	}

	// 幂等：再跑一次不应报错，标签仍在。
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("第二次 Run: %v", err)
	}
	if done, err := p.Check(context.Background(), pc); err != nil || !done {
		t.Fatalf("第二次之后 Check 应为 true，实际 done=%v err=%v", done, err)
	}
}

// Run 必须把 hosts[].labels 写到 worker Node，且不能凭空加 control-plane 标签。
func TestRunSetsWorkerLabels(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "w1", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}, Labels: map[string]string{"zone": "a"}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("w1")
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}})
	pc := &phase.Context{Cluster: cluster, Host: host, Client: client, Report: output.Discard()}
	p := &Phase{Client: client, Sleep: func(time.Duration) {}}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	node, err := client.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Labels["zone"] != "a" {
		t.Fatalf("worker label zone 未写入: %v", node.Labels)
	}
	if _, ok := node.Labels[constants.LabelControlPlane]; ok {
		t.Fatalf("纯 worker 不应有 control-plane 标签: %v", node.Labels)
	}
}

// TestRunKeepsExistingLabelsAndAddsDesired 固定"只增不删"语义：
// Node 上已有的标签（kubelet/云厂商/旧配置）不会被本 phase 删除。
func TestRunKeepsExistingLabelsAndAddsDesired(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "w1", Address: "10.0.0.2", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}, Labels: map[string]string{"zone": "a"}},
	}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("w1")
	client := fake.NewSimpleClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "w1",
			Labels: map[string]string{"old": "1", "kubernetes.io/hostname": "w1"},
		},
	})
	pc := &phase.Context{Cluster: cluster, Host: host, Client: client, Report: output.Discard()}
	p := &Phase{Client: client, Sleep: func(time.Duration) {}}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	node, err := client.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Labels["old"] != "1" || node.Labels["kubernetes.io/hostname"] != "w1" {
		t.Fatalf("已有标签被误删: %v", node.Labels)
	}
	if node.Labels["zone"] != "a" {
		t.Fatalf("新 label 未写入: %v", node.Labels)
	}
}
