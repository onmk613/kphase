package install

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestBuildDesiredSpecUsesActualNodeName 覆盖 hostname 节点名策略：
// 快照必须使用实际 NodeName（kubelet --hostname-override / etcd --name），
// 否则首次 install 的快照会与磁盘不一致，status/--diff 永久报漂移。
func TestBuildDesiredSpecUsesActualNodeName(t *testing.T) {
	opts := testOptions(t, "m1")
	host, ok := opts.Cluster.Cluster.Hosts.FindHost("m1")
	if !ok {
		t.Fatal("测试配置缺少 m1")
	}
	pc := &phase.Context{
		Cluster:       opts.Cluster,
		Host:          host,
		NodeNameValue: "wq-test1",
		BOM:           opts.BOM,
		Paths:         opts.Paths,
		Release:       opts.Release,
	}
	spec, err := buildDesiredSpec(pc)
	if err != nil {
		t.Fatalf("buildDesiredSpec: %v", err)
	}
	found := map[string]bool{}
	for _, f := range spec.Files {
		switch {
		case strings.HasSuffix(f.Path, "/kubelet.service"):
			found["kubelet"] = true
			if !strings.Contains(string(f.Content), "--hostname-override=wq-test1") {
				t.Errorf("kubelet.service 未使用实际 NodeName: %s", f.Content)
			}
		case strings.HasSuffix(f.Path, "/etcd.service"):
			found["etcd"] = true
			if !strings.Contains(string(f.Content), "--name=wq-test1") {
				t.Errorf("etcd.service 未使用实际 NodeName: %s", f.Content)
			}
		}
	}
	if !found["kubelet"] || !found["etcd"] {
		t.Fatalf("快照缺少 kubelet/etcd unit（kubelet=%v etcd=%v）", found["kubelet"], found["etcd"])
	}
}
