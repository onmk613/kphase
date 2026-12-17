package localproxy_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/loadbalancer"
	localproxyphase "github.com/onmk613/kphase/internal/phase/localproxy"
	"github.com/onmk613/kphase/internal/render"
)

// TestRunWritesStaticPodInBinaryMode 断言 binary 模式也写静态 Pod 清单，不写 unit。
func TestRunWritesStaticPodInBinaryMode(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}, {"m2", "10.0.0.2"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(loadbalancer.LocalProxyConfigPath(renderCtx(c))); err != nil {
		t.Errorf("haproxy.cfg 未落盘：%v", err)
	}
	if _, err := os.Stat(c.Paths.ManifestPath(constants.ComponentLocalProxy)); err != nil {
		t.Errorf("haproxy 静态 Pod 清单未落盘：%v", err)
	}
	if _, err := os.Stat(c.Paths.Resolve("/etc/systemd/system/haproxy.service")); !os.IsNotExist(err) {
		t.Errorf("binary 模式也不应再写 haproxy.service：%v", err)
	}
}

// TestRunIdempotent 断言内容没变时重复执行是幂等的。
func TestRunIdempotent(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("第二次 Run: %v", err)
	}
	if _, err := os.Stat(c.Paths.ManifestPath(constants.ComponentLocalProxy)); err != nil {
		t.Errorf("第二次 Run 后清单应当仍在：%v", err)
	}
}

// TestRunRendersStaticPodManifest 断言 staticpod 模式渲染清单而不是 unit。
func TestRunRendersStaticPodManifest(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")
	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(c.Paths.ManifestPath(constants.ComponentLocalProxy)); err != nil {
		t.Errorf("应当渲染静态 Pod 清单：%v", err)
	}
	if _, err := os.Stat(c.Paths.Resolve("/etc/systemd/system/haproxy.service")); !os.IsNotExist(err) {
		t.Errorf("staticpod 模式不应渲染 unit：%v", err)
	}
}

// TestRunKeepsFilesOfOtherComponents 与 network phase 同类：本机 desired 快照是
// 整机共享的，本地代理只能比较自己负责的文件，否则会把别的组件的文件
// （控制面清单、kubelet 配置……）判成"应删除"并真的删掉。
func TestRunKeepsFilesOfOtherComponents(t *testing.T) {
	doc := clusterDoc([][2]string{{"m1", "10.0.0.1"}})
	c := testContext(t, doc, "w1")

	foreign := []render.File{
		{Path: c.Paths.KubeletConfig(), Content: []byte("kubelet-config"), Mode: 0o644,
			Component: constants.ComponentKubelet, Kind: render.KindConfig},
		{Path: c.Paths.ManifestPath(constants.ComponentAPIServer), Content: []byte("apiserver-pod"), Mode: 0o644,
			Component: constants.ComponentAPIServer, Kind: render.KindManifest},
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

	p := &localproxyphase.Phase{}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range foreign {
		if _, err := os.Stat(f.Path); err != nil {
			t.Errorf("local-proxy phase 删掉了别的组件的文件 %s：%v", f.Path, err)
		}
	}
}
