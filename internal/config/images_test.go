package config

import (
	"strings"
	"testing"
)

func TestImageOverrides(t *testing.T) {
	c := DefaultCluster()
	c.Addons.CoreDNS.Image = "registry.example.com/kphase/coredns/coredns:v1.14.6"
	c.Worker.Runtime.Pause.Image = "registry.example.com/kphase/pause:3.10.2"
	c.Cluster.Network.KubeRouter.Image = "registry.example.com/kphase/kube-router:v2.12.0"
	c.Cluster.Network.KubeProxy.Image = "registry.example.com/kphase/kube-proxy:v1.37.4"
	got := c.ImageOverrides()
	if len(got) != 4 || got["coredns"] == "" || got["pause"] == "" ||
		got["kube-router"] == "" || got["kube-proxy"] == "" {
		t.Fatalf("ImageOverrides = %v", got)
	}
	var nilCluster *Cluster
	if got := nilCluster.ImageOverrides(); got != nil {
		t.Fatalf("nil cluster = %v", got)
	}
}

func TestImageOverridesSkipsEmptyImage(t *testing.T) {
	c := DefaultCluster()
	if got := c.ImageOverrides(); got != nil {
		t.Fatalf("空 image 不应产生覆盖: %v", got)
	}
}

func TestComponentImageValidation(t *testing.T) {
	for name, mutate := range map[string]func(*Cluster){
		"coredns":     func(c *Cluster) { c.Addons.CoreDNS.Image = "not-a-full-ref" },
		"pause":       func(c *Cluster) { c.Worker.Runtime.Pause.Image = " " },
		"kube-router": func(c *Cluster) { c.Cluster.Network.KubeRouter.Image = "registry.example.com/x" },
		"kube-proxy":  func(c *Cluster) { c.Cluster.Network.KubeProxy.Image = "registry.example.com/x:tag with space" },
	} {
		t.Run(name, func(t *testing.T) {
			c := DefaultCluster()
			mutate(c)
			if res := Validate(c); res.OK() {
				t.Fatal("非法镜像引用应被拒绝")
			}
		})
	}
}

func TestLoadClusterComponentImageOverrides(t *testing.T) {
	const doc = `cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [master]}
addons:
  coredns:
    version: v1.14.7
    image: registry.example.com/kphase/coredns/coredns:v1.14.6
worker:
  runtime:
    pause:
      version: "3.10.2"
      image: registry.example.com/kphase/pause:3.10.2
`
	c, err := LoadCluster([]byte(doc))
	if err != nil {
		t.Fatalf("LoadCluster: %v", err)
	}
	if got, want := c.Addons.CoreDNS.Image, "registry.example.com/kphase/coredns/coredns:v1.14.6"; got != want {
		t.Fatalf("coredns.image = %q, want %q", got, want)
	}
	if got, want := c.Addons.CoreDNS.Version, "v1.14.7"; got != want {
		t.Fatalf("coredns.version = %q, want %q", got, want)
	}
	if got, want := c.Worker.Runtime.Pause.Image, "registry.example.com/kphase/pause:3.10.2"; got != want {
		t.Fatalf("pause.image = %q, want %q", got, want)
	}
}

func TestLoadRejectsRemovedTopLevelImages(t *testing.T) {
	const doc = `cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [master]}
images:
  components:
    coredns: registry.example.com/kphase/coredns/coredns:v1.14.6
`
	if _, err := LoadCluster([]byte(doc)); err == nil || !strings.Contains(err.Error(), "images") {
		t.Fatalf("顶层 images 字段应已被删除并拒绝，err=%v", err)
	}
}
