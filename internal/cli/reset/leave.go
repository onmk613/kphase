package reset

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/render"
	kphasereset "github.com/onmk613/kphase/internal/reset"
	"github.com/onmk613/kphase/internal/systemd"
)

// newLeaveOptions 构造 leave 的集群侧参数。
// 三件事只在 CLI 层决定：
// - 本机节点名从 node.yaml 读取；
// - 本机是否是 etcd 成员（决定是否需要移除 etcd 成员与法定人数校验）；
// - 退群后的本机 reset 是否保留数据/主机改动（keepData/keepHostInit 原样透传）。
func newLeaveOptions(opts *options.GlobalOptions, keepData, keepHostInit, purge, force bool, newClient clusterClientFunc) (*kphasereset.LeaveOptions, error) {
	client, err := newClient(opts)
	if err != nil {
		return nil, fmt.Errorf("%w; if this host has no admin credential (for example a worker), run kubectl delete node <this node name> on a master, remove the etcd member manually, then run kphase reset on this host", err)
	}
	// 配置加载与 reset 同样严格：默认 cluster.yaml 存在但解析失败时按默认目录
	// 退群+清理会删错目录。
	cluster, err := loadClusterForReset(opts)
	if err != nil {
		return nil, err
	}
	paths := opts.Paths()
	if cluster != nil {
		paths = cluster.WithDataDirs(paths)
	}
	skips := dataDirSkipsFor(cluster, opts)
	lo := &kphasereset.LeaveOptions{
		Paths:              paths,
		Client:             client,
		Force:              force,
		DryRun:             opts.DryRun,
		Report:             opts.Reporter,
		KeepData:           keepData,
		KeepHostInit:       keepHostInit,
		Purge:              purge,
		ContainerdDataDir:  containerdDataDirFor(cluster),
		SkipKubeletData:    skips.Kubelet,
		SkipEtcdData:       skips.Etcd,
		SkipContainerdData: skips.Containerd,
		KubeRouterEnabled:  kubeRouterEnabledFor(cluster),
		StopKubelet: func(ctx context.Context) error {
			units := systemd.UnitController{Runner: execx.Default(), Report: opts.ReporterOrDiscard()}
			return units.Stop(ctx, constants.ComponentKubelet+".service")
		},
	}
	node, err := identity.NewStore(opts.Paths().Kphase()).Load()
	if err != nil {
		return nil, err
	}
	if node != nil {
		lo.NodeName = node.NodeName
	}
	if cluster == nil {
		opts.ReporterOrDiscard().Warnf("cannot read the cluster configuration: skipping etcd member detection and the role check needed to update the config generation; if this host is an etcd member, run kubectl delete node <name> on a master and remove the etcd member manually")
		return lo, nil
	}
	if lo.NodeName == "" {
		return lo, nil
	}
	configName := lo.NodeName
	if host, ok := cluster.Cluster.Hosts.FindHostByNodeName(lo.NodeName); ok {
		configName = host.Name
	}
	if host, ok := cluster.Cluster.Hosts.FindHost(configName); ok && render.RunsEtcd(&render.Context{Cluster: cluster, Host: host}) {
		lo.RemoveEtcdMember = true
		endpoints, ca, cert, key := kphasereset.EtcdEndpointsAndTLS(opts.Paths(), cluster)
		lo.Etcd = kphasereset.NewMembersClient(endpoints, ca, cert, key)
	}
	return lo, nil
}

// loadClusterForReset 是 reset/--leave 共用的配置加载：
// 显式 -f 读不到必须报错；默认 cluster.yaml 不存在允许（按默认值继续），
// 存在但解析失败必须报错——以前这里吞掉错误，自定义数据目录的
// `reset --purge` 会删默认目录而不清理真实目录。
func loadClusterForReset(opts *options.GlobalOptions) (*clusterconfig.Cluster, error) {
	if opts.ConfigPath != "" {
		return opts.LoadCluster()
	}
	path, exists := opts.ClusterConfigPath()
	if !exists {
		return nil, nil
	}
	cluster, err := opts.LoadCluster()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("default configuration %s exists but cannot be parsed; refusing to clean up with defaults (fix the configuration or pass the correct file with -f): %w", path, err)
	}
	return cluster, nil
}

// containerdDataDirFor 返回 purge 时要删除的 containerd 数据目录。
func containerdDataDirFor(cluster *clusterconfig.Cluster) string {
	if cluster != nil && cluster.Worker.Runtime.Containerd.Root != "" {
		return cluster.Worker.Runtime.Containerd.Root
	}
	return "/var/lib/containerd"
}

// kubeRouterEnabledFor 返回集群配置是否启用 kube-router；读不到配置时返回 nil，
// 由 reset 保守地跳过 CNI 配置清理。
func kubeRouterEnabledFor(cluster *clusterconfig.Cluster) *bool {
	if cluster == nil {
		return nil
	}
	enabled := cluster.KubeRouterEnabled()
	return &enabled
}

// printLeaveResult 输出 leave 的摘要。
// runErr 非 nil 时只能报失败（不得出现成功文案或 Host reset complete）；
// dry-run 只输出 would 语义，不宣称节点已经离群或主机已经重置。
func printLeaveResult(opts *options.GlobalOptions, res *kphasereset.LeaveResult, message string, runErr error) {
	report := opts.ReporterOrDiscard()
	if res != nil {
		if res.EtcdMemberRemoved {
			report.Infof("Removed etcd member %s (ID=%d)", res.NodeName, res.EtcdMemberID)
		}
		if res.NodeDeleted {
			report.Infof("Deleted Node object %s", res.NodeName)
		}
		if res.Reset && runErr == nil && !opts.DryRun {
			report.Infof("Host reset complete")
		}
		for _, item := range res.Skipped {
			report.Infof("Skipped: %s", item)
		}
		for _, item := range res.Warnings {
			report.Warnf("%s", item)
		}
	}
	if runErr != nil {
		report.Result(false, "This node has not left the cluster: %v", runErr)
		return
	}
	if opts.DryRun {
		report.Infof("dry-run: would leave the cluster and reset this host")
		return
	}
	if res == nil || message == "" {
		return
	}
	report.Result(true, "%s", message)
}
