package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/phase"
)

// intentRegistry 为所有 canonical phase 注册 stub，并在 failAt 第一次被调用时
// 写入残留 etcd 数据后返回错误（模拟 phase 中途失败）。
func intentRegistry(t *testing.T, failAt string, fail *bool) *phase.Registry {
	t.Helper()
	reg := phase.NewRegistry()
	for _, name := range phase.CanonicalOrder {
		n := name
		if err := reg.Register(&stubPhase{name: n, run: func(c *phase.Context) error {
			if n == failAt && fail != nil && *fail {
				*fail = false
				if err := os.MkdirAll(c.Paths.EtcdData(), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(c.Paths.EtcdData(), "member"), []byte("etcd-data"), 0o644); err != nil {
					return err
				}
				return errors.New("injected phase failure after etcd data was written")
			}
			return nil
		}}); err != nil {
			t.Fatalf("register phase %s: %v", n, err)
		}
	}
	return reg
}

// seedUnfinishedInit 跑一次在 etcd 阶段失败的 init，返回生成的 clusterID。
func seedUnfinishedInit(t *testing.T, opts *Options) string {
	t.Helper()
	fail := true
	opts.Registry = intentRegistry(t, "etcd", &fail)
	if _, err := runForTest(context.Background(), opts); err == nil {
		t.Fatal("init should fail at the injected etcd phase")
	}
	intent, err := loadInstallIntent(opts.Paths)
	if err != nil {
		t.Fatalf("load install intent: %v", err)
	}
	if intent == nil || intent.ClusterID == "" {
		t.Fatalf("failing init must leave install intent with clusterID, got %+v", intent)
	}
	if _, err := os.Stat(opts.Paths.NodeConfig()); !os.IsNotExist(err) {
		t.Fatalf("node.yaml must not exist after a failed init: err=%v", err)
	}
	residual, err := hasRegularFiles(opts.Paths.EtcdData())
	if err != nil || !residual {
		t.Fatalf("seed should leave etcd data: residual=%v err=%v", residual, err)
	}
	return intent.ClusterID
}

// TestInitIntentAllowsResumeAndReusesClusterID: 有匹配的安装进行中记录时，
// 即使 etcd 已有残留数据，原 init 命令也必须能续跑并复用同一个 clusterID；
// 全部提交完成后记录被清除。
func TestInitIntentAllowsResumeAndReusesClusterID(t *testing.T) {
	opts := initOptions(t, "m1")
	firstID := seedUnfinishedInit(t, opts)
	if !PendingInit(opts.Paths) {
		t.Fatal("PendingInit must report the unfinished install record")
	}

	// 模拟新进程：内存里的 clusterID 为空，只能靠磁盘上的 intent 恢复。
	opts.ClusterID = ""
	opts.Registry = intentRegistry(t, "", nil)
	plan, err := Decide(context.Background(), opts)
	if err != nil {
		t.Fatalf("Decide should resume matching unfinished install despite etcd data: %v", err)
	}
	if plan.Action != ActionInit {
		t.Fatalf("action = %s, want init", plan.Action)
	}
	if opts.ClusterID != firstID {
		t.Fatalf("resumed init must reuse clusterID %s, got %q", firstID, opts.ClusterID)
	}
	result, err := RunPlan(context.Background(), opts, plan)
	if err != nil {
		t.Fatalf("resume RunPlan: %v", err)
	}
	if result.ClusterID != firstID {
		t.Fatalf("result clusterID = %q, want %q", result.ClusterID, firstID)
	}
	node, err := (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil || node == nil {
		t.Fatalf("node.yaml after resume: node=%v err=%v", node, err)
	}
	if node.ClusterID != firstID {
		t.Fatalf("node.yaml clusterID = %q, want reused %q", node.ClusterID, firstID)
	}
	if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
		t.Fatalf("install intent must be cleared after a successful init: err=%v", err)
	}
	if PendingInit(opts.Paths) {
		t.Fatal("PendingInit must be false after a completed init")
	}
}

// TestInitIntentMismatchIsRejected: 记录存在但与当前身份/配置不匹配时必须
// 明确拒绝（--force-init 也不能静默换掉原 clusterID）。
func TestInitIntentMismatchIsRejected(t *testing.T) {
	opts := initOptions(t, "m1")
	firstID := seedUnfinishedInit(t, opts)
	opts.ClusterID = ""
	opts.Registry = intentRegistry(t, "", nil)

	// 配置变化（controlPlane.endpoint 属于共享摘要）。
	opts.Cluster.ControlPlane.Endpoint = "https://10.0.0.200:6443"
	if _, err := Decide(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "unfinished install record") ||
		!strings.Contains(err.Error(), firstID) ||
		!strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched config must be rejected with the recorded clusterID, got %v", err)
	}
	// 显式 --force-init 也不绕过不匹配。
	opts.ForceInit = true
	if _, err := Decide(context.Background(), opts); err == nil {
		t.Fatal("--force-init must not silently replace a mismatched unfinished clusterID")
	}
	opts.ForceInit = false

	// 改回配置但换成另一台主机身份：同样必须拒绝。
	opts.Cluster.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	opts.Node = "m2"
	if _, err := Decide(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "local identity differs") {
		t.Fatalf("mismatched host identity must be rejected, got %v", err)
	}
}

// TestForceInitReusesUnfinishedClusterID: 显式 --force-init 的灾难恢复语义
// 保留（允许覆盖残留数据），但未完成安装的 clusterID 不能被静默换新。
func TestForceInitReusesUnfinishedClusterID(t *testing.T) {
	opts := initOptions(t, "m1")
	firstID := seedUnfinishedInit(t, opts)

	opts.ClusterID = ""
	opts.ForceInit = true
	opts.Registry = intentRegistry(t, "", nil)
	plan, err := Decide(context.Background(), opts)
	if err != nil {
		t.Fatalf("--force-init with a matching intent should be allowed: %v", err)
	}
	if opts.ClusterID != firstID {
		t.Fatalf("--force-init must reuse unfinished clusterID %s, got %q", firstID, opts.ClusterID)
	}
	if _, err := RunPlan(context.Background(), opts, plan); err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	node, err := (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil || node == nil || node.ClusterID != firstID {
		t.Fatalf("node.yaml must record the original clusterID %s: node=%+v err=%v", firstID, node, err)
	}
}

// TestForceInitWithoutIntentStillRebuilds: 没有未完成记录时，已安装节点上的
// 显式 --force-init 仍然是灾难恢复逃生口，并生成新的 clusterID。
func TestForceInitWithoutIntentStillRebuilds(t *testing.T) {
	opts := initOptions(t, "m1")
	firstID := seedUnfinishedInit(t, opts)
	opts.Registry = intentRegistry(t, "", nil)
	if _, err := runForTest(context.Background(), opts); err != nil {
		t.Fatalf("complete init: %v", err)
	}
	// 正常完成：intent 已清理，node.yaml 记录 firstID。
	if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
		t.Fatalf("intent should be cleared after completion: %v", err)
	}

	recovery := initOptions(t, "m1")
	recovery.Paths = opts.Paths
	recovery.Resolver = &identity.Resolver{
		NodeConfigPath: opts.Paths.NodeConfig(),
		Hostname:       func() (string, error) { return "m1", nil },
	}
	recovery.ForceInit = true
	recovery.Registry = intentRegistry(t, "", nil)
	plan, err := Decide(context.Background(), recovery)
	if err != nil {
		t.Fatalf("explicit --force-init on an installed node must still work: %v", err)
	}
	result, err := RunPlan(context.Background(), recovery, plan)
	if err != nil {
		t.Fatalf("forced rebuild: %v", err)
	}
	if result.ClusterID == "" || result.ClusterID == firstID {
		t.Fatalf("disaster recovery without an unfinished record should generate a fresh clusterID, got %q (old %q)", result.ClusterID, firstID)
	}
	node, err := (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil || node == nil || node.ClusterID != result.ClusterID {
		t.Fatalf("node.yaml after forced rebuild: node=%+v err=%v", node, err)
	}
}

// TestInterruptedForceInitKeepsNewClusterID: 已安装节点上显式 --force-init
// 生成新 clusterID 后中途失败时，node.yaml 仍是旧 ID；重跑必须继续显式
// --force-init 并复用 intent 里的新 ID，而不是换第三个 ID 或被卡死。
func TestInterruptedForceInitKeepsNewClusterID(t *testing.T) {
	opts := initOptions(t, "m1")
	if err := (&identity.Store{Dir: opts.Paths.Kphase()}).Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-old",
		HostName:  "m1",
		NodeName:  "m1",
		Address:   "10.0.0.1",
		Roles:     []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker},
	}); err != nil {
		t.Fatal(err)
	}
	opts.ForceInit = true
	fail := true
	opts.Registry = intentRegistry(t, "etcd", &fail)
	if _, err := runForTest(context.Background(), opts); err == nil {
		t.Fatal("forced init should fail at the injected etcd phase")
	}
	intent, err := loadInstallIntent(opts.Paths)
	if err != nil || intent == nil {
		t.Fatalf("intent after failed forced init: %+v err=%v", intent, err)
	}
	newID := intent.ClusterID
	if newID == "" || newID == "cid-old" {
		t.Fatalf("force-init should have generated a new clusterID, got %q", newID)
	}
	node, err := (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil || node == nil || node.ClusterID != "cid-old" {
		t.Fatalf("node.yaml must still record the old clusterID until commit: node=%+v err=%v", node, err)
	}
	opts.ClusterID = ""
	opts.ForceInit = false
	opts.Registry = intentRegistry(t, "", nil)
	if _, err := Decide(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "--force-init") ||
		!strings.Contains(err.Error(), newID) {
		t.Fatalf("continuing an interrupted forced init without --force-init must be refused, got %v", err)
	}
	opts.ForceInit = true
	plan, err := Decide(context.Background(), opts)
	if err != nil {
		t.Fatalf("rerun with --force-init should continue: %v", err)
	}
	if opts.ClusterID != newID {
		t.Fatalf("clusterID = %q, want the recorded %q", opts.ClusterID, newID)
	}
	if _, err := RunPlan(context.Background(), opts, plan); err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	node, err = (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil || node == nil || node.ClusterID != newID {
		t.Fatalf("node.yaml must commit the recorded clusterID %s: node=%+v err=%v", newID, node, err)
	}
	if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
		t.Fatalf("intent must be cleared after success: %v", err)
	}
}

// TestInitIntentAfterNodeConfigCommitWindow: 模拟 node.yaml 已写、intent 尚未
// 清理的崩溃窗口。原 init 命令应能识别匹配记录继续提交；改走完整 node repair
// 也应成功并清掉残留记录。
func TestInitIntentAfterNodeConfigCommitWindow(t *testing.T) {
	t.Run("resume init", func(t *testing.T) {
		opts := initOptions(t, "m1")
		firstID := seedUnfinishedInit(t, opts)
		store := &identity.Store{Dir: opts.Paths.Kphase()}
		intent, err := loadInstallIntent(opts.Paths)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(&clusterconfig.NodeConfig{
			ClusterID: firstID,
			HostName:  intent.HostName,
			NodeName:  intent.NodeName,
			Address:   intent.Address,
			Roles:     append([]clusterconfig.Role(nil), intent.Roles...),
		}); err != nil {
			t.Fatal(err)
		}
		opts.ClusterID = ""
		opts.Registry = intentRegistry(t, "", nil)
		plan, err := Decide(context.Background(), opts)
		if err != nil {
			t.Fatalf("init should resume after node.yaml was committed but intent remained: %v", err)
		}
		if opts.ClusterID != firstID {
			t.Fatalf("clusterID = %q, want %q", opts.ClusterID, firstID)
		}
		if _, err := RunPlan(context.Background(), opts, plan); err != nil {
			t.Fatalf("RunPlan: %v", err)
		}
		if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
			t.Fatalf("intent must be cleared after completed init: %v", err)
		}
	})

	t.Run("node repair", func(t *testing.T) {
		opts := initOptions(t, "m1")
		firstID := seedUnfinishedInit(t, opts)
		intent, err := loadInstallIntent(opts.Paths)
		if err != nil {
			t.Fatal(err)
		}
		if err := (&identity.Store{Dir: opts.Paths.Kphase()}).Save(&clusterconfig.NodeConfig{
			ClusterID: firstID,
			HostName:  intent.HostName,
			NodeName:  intent.NodeName,
			Address:   intent.Address,
			Roles:     append([]clusterconfig.Role(nil), intent.Roles...),
		}); err != nil {
			t.Fatal(err)
		}
		opts.ClusterID = ""
		opts.ForceAction = ActionSync
		opts.Registry = intentRegistry(t, "", nil)
		plan, err := Decide(context.Background(), opts)
		if err != nil {
			t.Fatalf("node repair after the commit window: %v", err)
		}
		if plan.Action != ActionSync {
			t.Fatalf("action = %s, want sync", plan.Action)
		}
		if _, err := RunPlan(context.Background(), opts, plan); err != nil {
			t.Fatalf("RunPlan: %v", err)
		}
		if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
			t.Fatalf("successful full node repair must clear the leftover intent: %v", err)
		}
	})
}

// TestInitWithoutIntentStillRejectsResidualEtcd 固定保护语义不变：没有匹配的
// intent 时，残留 etcd 数据仍要求显式 --force-init。
func TestInitWithoutIntentStillRejectsResidualEtcd(t *testing.T) {
	opts := initOptions(t, "m1")
	if err := os.MkdirAll(opts.Paths.EtcdData(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.Paths.EtcdData(), "member"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(context.Background(), opts); err == nil ||
		!strings.Contains(err.Error(), "--force-init") {
		t.Fatalf("residual etcd data without intent must require --force-init, got %v", err)
	}
}

// TestDryRunDoesNotWriteInstallIntent: dry-run 不应产生新的集群身份记录。
func TestDryRunDoesNotWriteInstallIntent(t *testing.T) {
	opts := initOptions(t, "m1")
	opts.DryRun = true
	opts.Registry = intentRegistry(t, "", nil)
	if _, err := runForTest(context.Background(), opts); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if _, err := os.Stat(installIntentPath(opts.Paths)); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not write install intent: %v", err)
	}
}
