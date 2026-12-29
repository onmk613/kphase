package status

import (
	"context"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// TestCollectWithoutConfig 覆盖“配置缺失也能给出本机状态”的路径：
// status 不应因为读不到 cluster.yaml 就整体失败。
func TestCollectWithoutConfig(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if rep.DataDir == "" {
		t.Fatal("DataDir 不能为空")
	}
	if !strings.Contains(rep.DataDir, opts.BasePaths.Root) {
		t.Fatalf("DataDir %q 未重定位到测试根", rep.DataDir)
	}
}

// TestRequiredUnitsIncludesKubeVIPOnlyWhenEnabled 固定 status --check 对
// kube-vip 的覆盖：启用时 master 必须 active/enabled，关闭时不要求。
func TestRequiredUnitsIncludesKubeVIPOnlyWhenEnabled(t *testing.T) {
	cluster := &clusterconfig.Cluster{}
	cluster.ControlPlane.KubeVIP = &clusterconfig.KubeVIPSpec{Enabled: true, Address: "10.0.0.100"}
	if !requiredUnits(cluster, []string{"master"})[kubeVipUnit] {
		t.Fatal("启用 kube-vip 的 master 必须要求 kube-vip.service")
	}
	if requiredUnits(cluster, []string{"worker"})[kubeVipUnit] {
		t.Fatal("worker 不应要求 kube-vip.service")
	}
	cluster.ControlPlane.KubeVIP.Enabled = false
	if requiredUnits(cluster, []string{"master"})[kubeVipUnit] {
		t.Fatal("关闭 kube-vip 后不应要求 kube-vip.service")
	}
}

// TestChecksNodeReadyRoles 固定纯控制面 master 不检查 Node Ready；
// 混合节点与纯 worker 仍要检查。
func TestChecksNodeReadyRoles(t *testing.T) {
	cases := []struct {
		name  string
		roles []string
		want  bool
	}{
		{"pure master", []string{"master"}, false},
		{"hybrid master", []string{"master", "worker"}, true},
		{"worker", []string{"worker"}, true},
		{"unknown", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checksNodeReady(tc.roles); got != tc.want {
				t.Fatalf("checksNodeReady(%v) = %v, want %v", tc.roles, got, tc.want)
			}
		})
	}
}
