package network_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
	"github.com/onmk613/kphase/internal/render"
)

// TestRunKeepsFilesOfOtherComponents 覆盖真机踩到的严重缺陷。
// 本机 desired 快照是**整机共享**的（install / node repair 共同维护）。
// network phase 不能碰别的组件的文件（控制面清单、kubelet 配置等）。
func TestRunKeepsFilesOfOtherComponents(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
	client := fake.NewSimpleClientset()

	foreign := []render.File{
		{Path: c.Paths.ManifestPath(constants.ComponentEtcd), Content: []byte("etcd-pod"), Mode: 0o644,
			Component: constants.ComponentEtcd, Kind: render.KindManifest},
		{Path: c.Paths.KubeletConfig(), Content: []byte("kubelet-config"), Mode: 0o644,
			Component: constants.ComponentKubelet, Kind: render.KindConfig},
	}
	snap := &render.Spec{Node: c.NodeName(), Files: append([]render.File(nil), foreign...)}
	if err := render.NewStore(c.Paths).Write(snap); err != nil {
		t.Fatalf("写入快照失败：%v", err)
	}
	for _, f := range foreign {
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.Path, f.Content, os.FileMode(f.Mode)); err != nil {
			t.Fatal(err)
		}
	}

	p := &networkphase.Phase{Client: client}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range foreign {
		if _, err := os.Stat(f.Path); err != nil {
			t.Errorf("network phase 删掉了别的组件的文件 %s：%v", f.Path, err)
		}
	}
}
