package addon

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/clusterops"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

// TestCoreDNSMergesUserCorefile 固定 CoreDNS 的合并语义（现在发生在渲染侧）：
// 受管区块被替换，区块外的用户内容保留；合并结果与集群一致时 Check=true。
func TestCoreDNSMergesUserCorefile(t *testing.T) {
	ctx := context.Background()
	existing := "user-before\n" + clusterops.CoreDNSBlockBegin + "\nold-managed\n" + clusterops.CoreDNSBlockEnd + "\nuser-after\n"
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace},
		Data:       map[string]string{"Corefile": existing},
	})
	p := testPhaseWithCoreDNS(t, client, clusterops.CoreDNS{
		ClusterDNS: "10.96.0.10", Domain: "cluster.local", Replicas: 1,
		Upstream: []string{"/etc/resolv.conf"}, Image: "example.invalid/coredns:test",
	})
	if err := p.Run(ctx, &phase.Context{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := cm.Data["Corefile"]
	for _, want := range []string{"user-before", "user-after", clusterops.CoreDNSBlockBegin} {
		if !strings.Contains(got, want) {
			t.Fatalf("Corefile 缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "old-managed") {
		t.Fatalf("Corefile 仍含旧受管块:\n%s", got)
	}
	markDeploymentReady(t, client, "coredns")
	if done, err := p.Check(ctx, &phase.Context{}); err != nil || !done {
		t.Fatalf("受管区块最新且用户段保留时 Check = (%v,%v)", done, err)
	}
}

// TestCheckRealCoreDNSContent 覆盖真实 CoreDNS addon 的全部对象类型
// （ServiceAccount/ClusterRole/Binding/ConfigMap/Deployment/Service），
// 防止内容比较只在最小对象集上成立。
func TestCheckRealCoreDNSContent(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	p := testPhaseWithCoreDNS(t, client, clusterops.CoreDNS{
		ClusterDNS: "10.96.0.10",
		Domain:     "cluster.local",
		Replicas:   1,
		Upstream:   []string{"/etc/resolv.conf"},
		Image:      "example.invalid/coredns:test",
	})
	if err := p.Run(ctx, &phase.Context{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	markDeploymentReady(t, client, "coredns")
	if done, err := p.Check(ctx, &phase.Context{}); err != nil || !done {
		t.Fatalf("真实 CoreDNS 对象 ready 后 Check = (%v,%v)", done, err)
	}
	if err := p.Run(ctx, &phase.Context{}); err != nil {
		t.Fatalf("second Run: %v", err)
	}
}
