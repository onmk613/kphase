package addon

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/clusterops"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// objOf 把一个 typed 对象包装成 render.Object（与生产渲染一致）。
func objOf(kind, namespace, name string, v any) render.Object {
	return render.NewClusterObject(kind, namespace, name, v)
}

// compOf 构造一个测试用的组件。
func compOf(name string, objs ...render.Object) component {
	set := &render.ObjectSet{}
	set.Add(objs...)
	return component{name: name, objects: set}
}

func testDeployment(name string) *appsv1.Deployment {
	replicas := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: constants.KubeSystemNamespace},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  name,
					Image: "example.invalid/" + name + ":v1",
				}}},
			},
		},
	}
}

// testPhase 注入现成的组件集合（只测 phase 逻辑，不走渲染）。
func testPhase(client *fake.Clientset, comps ...component) *Phase {
	if comps == nil {
		comps = []component{}
	}
	return &Phase{Client: client, components: comps}
}

// testPhaseWithCoreDNS 用真实 CoreDNS 渲染（含"保留集群现状"的合并）。
func testPhaseWithCoreDNS(t *testing.T, client *fake.Clientset, list ...clusterops.CoreDNS) *Phase {
	t.Helper()
	p := &Phase{Client: client}
	comps, err := p.componentsFor(context.Background(), client, list)
	if err != nil {
		t.Fatalf("渲染 CoreDNS: %v", err)
	}
	p.components = comps
	return p
}

func markDeploymentReady(t *testing.T, client *fake.Clientset, name string) {
	t.Helper()
	ctx := context.Background()
	dep, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("读取 Deployment %s: %v", name, err)
	}
	dep.Generation = 1
	dep.Status.ObservedGeneration = 1
	dep.Status.AvailableReplicas = 1
	dep.Status.Replicas = 1
	dep.Status.ReadyReplicas = 1
	dep.Status.UpdatedReplicas = 1
	if _, err := client.AppsV1().Deployments(constants.KubeSystemNamespace).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("更新 Deployment 状态: %v", err)
	}
}

// findObject 在对象集合里按 kind/name 查找。
func findObject(set *render.ObjectSet, kind, name string) (render.Object, bool) {
	for _, o := range set.Objects() {
		if o.Kind() == kind && o.Name() == name {
			return o, true
		}
	}
	return nil, false
}
