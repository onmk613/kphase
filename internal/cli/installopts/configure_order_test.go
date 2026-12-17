package installopts

import (
	"context"
	"io"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
	installpkg "github.com/onmk613/kphase/internal/install"
)

// installedOptions 构造一个"已安装为 master-1（固定 NodeName）"的 sync 场景。
func installedOptions(t *testing.T, release string) (*options.GlobalOptions, *clusterconfig.Cluster) {
	t.Helper()
	cluster := clusterconfig.DefaultCluster()
	first := &cluster.Cluster.Hosts[0]
	first.NodeName = "master-1" // 固定 NodeName，避免依赖测试机 hostname

	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Node = first.Name
	opts.AllowAddressMismatch = true
	opts.DryRun = true
	store := &identity.Store{Dir: opts.Paths().Kphase()}
	if err := store.Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-1", HostName: first.Name, NodeName: "master-1",
		Roles:   []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker},
		Release: release,
	}); err != nil {
		t.Fatal(err)
	}
	return opts, cluster
}

// TestRunInstallConfigureRunsBeforeDecide 固定一个真实缺陷的修复：
// --rebind-identity / --allow-release-mismatch 以前在 configure 回调里才映射到
// install.Options，而 configure 晚于第一次 Decide，于是这两个 flag 永远到不了
// 判定逻辑，用户收到的错误让他加的 flag 正是他已经加了的那个。
func TestRunInstallConfigureRunsBeforeDecide(t *testing.T) {
	t.Run("rebind-identity 允许 --node 指向其他节点", func(t *testing.T) {
		opts, cluster := installedOptions(t, "")
		cluster.Cluster.Hosts = append(cluster.Cluster.Hosts, clusterconfig.Host{
			Name: "other", Address: "10.9.9.9", NodeName: "other",
			Roles: []clusterconfig.Role{clusterconfig.RoleWorker},
		})
		opts.Node = "other"
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetOut(io.Discard)
		if _, ran, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionSync, nil,
			func(io *installpkg.Options) error { io.RebindIdentity = true; return nil }); err != nil || ran {
			t.Fatalf("带 --rebind-identity 的 dry-run 应成功且不执行，err=%v ran=%v", err, ran)
		}
	})

	t.Run("allow-release-mismatch 允许跨 release 修复", func(t *testing.T) {
		opts, cluster := installedOptions(t, "v0.0.0-other")
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetOut(io.Discard)
		if _, ran, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionSync, nil,
			func(io *installpkg.Options) error { io.AllowReleaseMismatch = true; return nil }); err != nil || ran {
			t.Fatalf("带 --allow-release-mismatch 的 dry-run 应成功且不执行，err=%v ran=%v", err, ran)
		}
	})

	t.Run("不带 flag 仍然拒绝", func(t *testing.T) {
		opts, cluster := installedOptions(t, "v0.0.0-other")
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetOut(io.Discard)
		_, _, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionSync, nil, nil)
		if err == nil {
			t.Fatal("跨 release 修复不带 --allow-release-mismatch 必须被拒绝")
		}
	})
}
