package status

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/render"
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

// TestCheckFailsClosedWhenConfigUnreadable 固定 P1-11：展示模式可以缺配置，
// 但 --check 不能把“无法读取配置/身份/快照”当成健康。
func TestCheckFailsClosedWhenConfigUnreadable(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.ConfigPath = filepath.Join(opts.BasePaths.Root, "missing-cluster.yaml")
	store := &identity.Store{Dir: opts.BasePaths.Kphase()}
	if err := store.Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-1", HostName: "m1", NodeName: "m1",
		Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster},
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	rep.Problems = rep.problems()
	joined := strings.Join(rep.Problems, "\n")
	for _, want := range []string{"读取集群配置失败", "缺少 desired 快照"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("--check 必须把无法验证的原因列为问题，缺少 %q：%v", want, rep.Problems)
		}
	}
}

func TestReportProblems(t *testing.T) {
	ready := false
	active := true
	rep := &Report{Installed: true, NodeReady: &ready}
	rep.Problems = rep.problems()
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "未 Ready") {
		t.Fatalf("NodeNotReady 应成为问题，got %v", rep.Problems)
	}

	rep = &Report{
		Installed:    true,
		DesiredDrift: []string{"x"},
		Pending:      []string{"kubelet"},
		Certs:        &CertView{Expired: 1},
		Units: []UnitView{
			{Unit: "kubelet.service", Required: true, Active: &active},
			{Unit: "kube-apiserver.service", Required: true},
			{Unit: "kphase-cert-renew.service", Result: "failed"},
		},
	}
	problems := rep.problems()
	for _, want := range []string{"漂移", "未完成的重启", "已过期", "kube-apiserver", "timer 上次执行失败"} {
		found := false
		for _, p := range problems {
			if strings.Contains(p, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("problems 缺少 %q：%v", want, problems)
		}
	}
}

// TestIgnorableEtcdBootstrapDrift 覆盖多 master/扩容场景：数据目录已初始化后
// etcd 不再读取 --initial-cluster*，status 不能把这类 unit 差异报成漂移。
func TestIgnorableEtcdBootstrapDrift(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "etcd.service")
	live := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380\n--initial-cluster-state=new\n--quota-backend-bytes=2147483648\n"
	if err := os.WriteFile(path, []byte(live), 0o644); err != nil {
		t.Fatal(err)
	}
	item := func(desired string) render.DriftItem {
		return render.DriftItem{
			File: render.File{
				Path:      path,
				Content:   []byte(desired),
				Mode:      0o644,
				Component: constants.ComponentEtcd,
			},
			State: render.DriftModified,
		}
	}
	bootstrapOnly := "--name=m1\n--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380\n--initial-cluster-state=existing\n--quota-backend-bytes=2147483648\n"
	if !ignorableEtcdBootstrapDrift(item(bootstrapOnly), true) {
		t.Fatal("已初始化后仅 bootstrap flag 不同应被忽略")
	}
	if ignorableEtcdBootstrapDrift(item(bootstrapOnly), false) {
		t.Fatal("未初始化时 bootstrap flag 不同必须报漂移")
	}
	quotaChanged := strings.Replace(bootstrapOnly, "2147483648", "1073741824", 1)
	if ignorableEtcdBootstrapDrift(item(quotaChanged), true) {
		t.Fatal("其他 flag 变化必须报漂移")
	}
	modeChanged := item(bootstrapOnly)
	modeChanged.File.Mode = 0o600
	if ignorableEtcdBootstrapDrift(modeChanged, true) {
		t.Fatal("权限变化必须报漂移")
	}
	notEtcd := item(bootstrapOnly)
	notEtcd.File.Component = "kubelet"
	if ignorableEtcdBootstrapDrift(notEtcd, true) {
		t.Fatal("非 etcd 文件不能套用该规则")
	}
}
