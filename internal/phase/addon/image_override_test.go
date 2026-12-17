package addon

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestAddonsUseImageOverride 固定按组件镜像覆盖：addon 渲染必须与其它组件
// 使用同一份生效 BOM，没有全局仓库前缀。
func TestAddonsUseImageOverride(t *testing.T) {
	cluster := clusterconfig.DefaultCluster()
	effective, err := bom.MustLoad().WithImageOverrides(map[string]string{
		"coredns": "registry.example.com:5000/mirror/coredns/coredns:" + bom.MustLoad().ComponentVersion("coredns"),
	})
	if err != nil {
		t.Fatalf("WithImageOverrides: %v", err)
	}
	c := &phase.Context{Cluster: cluster, BOM: effective, Report: output.Discard()}
	comps, err := (&Phase{}).enabledComponents(context.Background(), c, nil)
	if err != nil {
		t.Fatalf("enabledComponents: %v", err)
	}
	if len(comps) != 1 {
		t.Fatalf("组件数 = %d", len(comps))
	}
	o, ok := findObject(comps[0].objects, "Deployment", "coredns")
	if !ok {
		t.Fatal("缺少 coredns Deployment")
	}
	data, err := o.Data()
	if err != nil {
		t.Fatal(err)
	}
	var dep appsv1.Deployment
	if err := yaml.Unmarshal(data, &dep); err != nil {
		t.Fatal(err)
	}
	image := dep.Spec.Template.Spec.Containers[0].Image
	if !strings.HasPrefix(image, "registry.example.com:5000/mirror/") {
		t.Fatalf("coredns image = %q，未使用按组件镜像覆盖", image)
	}
}
