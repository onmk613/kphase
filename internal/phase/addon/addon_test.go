package addon

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

// TestRunAppliesAndCheckReportsApplied 覆盖 addon phase 的真实 apply 路径：
// Run 写入对象后 Check 立即为 true（apply 即收敛，Deployment ready 不属于 phase 判据）。
func TestRunAppliesAndCheckReportsApplied(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	p := testPhase(client, compOf("coredns",
		objOf("ServiceAccount", constants.KubeSystemNamespace, "coredns",
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace}}),
		objOf("ConfigMap", constants.KubeSystemNamespace, "coredns",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace}, Data: map[string]string{"Corefile": "managed"}}),
		objOf("Deployment", constants.KubeSystemNamespace, "coredns", testDeployment("coredns")),
	))
	c := &phase.Context{}

	if done, err := p.Check(ctx, c); err != nil || done {
		t.Fatalf("Run 之前 Check = (%v,%v)，期望 false", done, err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := client.CoreV1().ServiceAccounts(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{}); err != nil {
		t.Fatalf("ServiceAccount 未创建: %v", err)
	}
	if _, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{}); err != nil {
		t.Fatalf("Deployment 未创建: %v", err)
	}
	if done, err := p.Check(ctx, c); err != nil || !done {
		t.Fatalf("对象已 apply 后 Check = (%v,%v)，期望 true", done, err)
	}
}

// TestAddonNotAppliedDuringJoin：CoreDNS 等附加组件是集群级对象，
// 只能在首次 init 和 master repair 中收敛，join 不得用本地配置重写。
func TestAddonNotAppliedDuringJoin(t *testing.T) {
	master := &clusterconfig.Host{Roles: []clusterconfig.Role{clusterconfig.RoleMaster}}
	p := &Phase{}
	if p.Applies(&phase.Context{Host: master, IsJoinNode: true}) {
		t.Fatal("join 不应应用 addon")
	}
	if !p.Applies(&phase.Context{Host: master}) {
		t.Fatal("master repair 应继续应用 addon")
	}
}

// TestRunRemovesDisabledAddons 固定"关闭 addon 必须删除旧对象"，
// 而不是只停止 apply、让旧 Deployment 继续运行。
func TestRunRemovesDisabledAddons(t *testing.T) {
	ctx := context.Background()
	disabled := false
	cfg := &clusterconfig.Cluster{}
	cfg.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(cfg)
	cfg.Addons.CoreDNS.Enabled = &disabled

	client := fake.NewSimpleClientset(
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace}},
	)
	p := &Phase{Client: client}
	c := &phase.Context{Cluster: cfg, BOM: bom.MustLoad()}
	if done, err := p.Check(ctx, c); err != nil || done {
		t.Fatalf("禁用 addon 仍有遗留对象时 Check = (%v,%v)", done, err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("CoreDNS ConfigMap 未被删除: %v", err)
	}
	if _, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("CoreDNS Deployment 未被删除: %v", err)
	}
	if done, err := p.Check(ctx, c); err != nil || !done {
		t.Fatalf("清理后 Check = (%v,%v)", done, err)
	}
}
