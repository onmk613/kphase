package addon

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

// TestCheckDetectsReplicaDrift 固定"期望 1 副本、实际 2 副本"的缩放场景：
// 只看 AvailableReplicas 会把 2 >= 1 误判为完成，副本永远缩不下去。
func TestCheckDetectsReplicaDrift(t *testing.T) {
	ctx := context.Background()
	actual := testDeployment("coredns")
	two := int32(2)
	actual.Spec.Replicas = &two
	client := fake.NewSimpleClientset(actual)
	dep, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep.Generation = 2
	dep.Status.ObservedGeneration = 2
	dep.Status.Replicas = 2
	dep.Status.UpdatedReplicas = 2
	dep.Status.ReadyReplicas = 2
	dep.Status.AvailableReplicas = 2
	if _, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	p := testPhase(client, compOf("coredns", objOf("Deployment", constants.KubeSystemNamespace, "coredns", testDeployment("coredns"))))
	if done, err := p.Check(ctx, &phase.Context{}); err != nil || done {
		t.Fatalf("副本数与期望不符时 Check = (%v,%v)，期望 false", done, err)
	}
}

// TestCheckDetectsConfigMapContentDrift 固定：对象内容变化必须让 Check=false，
// 否则 phase runner 会跳过 Run，内容变更就是空操作。
func TestCheckDetectsConfigMapContentDrift(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	p := testPhase(client, compOf("coredns",
		objOf("ConfigMap", constants.KubeSystemNamespace, "coredns",
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: constants.KubeSystemNamespace}, Data: map[string]string{"payload": "desired"}}),
		objOf("Deployment", constants.KubeSystemNamespace, "coredns", testDeployment("coredns")),
	))
	if err := p.Run(ctx, &phase.Context{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	markDeploymentReady(t, client, "coredns")
	if done, err := p.Check(ctx, &phase.Context{}); err != nil || !done {
		t.Fatalf("内容一致且 ready 时 Check = (%v,%v)", done, err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data["payload"] = "drifted"
	if _, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if done, err := p.Check(ctx, &phase.Context{}); err != nil || done {
		t.Fatalf("带外修改后 Check = (%v,%v)，期望 false", done, err)
	}
	if err := p.Run(ctx, &phase.Context{}); err != nil {
		t.Fatalf("修复 Run: %v", err)
	}
	cm, _ = client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).Get(ctx, "coredns", metav1.GetOptions{})
	if cm.Data["payload"] != "desired" {
		t.Fatalf("内容未收敛：%+v", cm.Data)
	}
}
