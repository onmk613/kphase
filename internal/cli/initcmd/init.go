package initcmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/installopts"
	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	installpkg "github.com/onmk613/kphase/internal/install"
)

// initLong 是 `kphase init` 的帮助说明。
const initLong = "Bootstrap a new cluster (must be run on one master).\n\n" +
	"init creates only the cluster itself: host baseline, PKI, control plane, cluster-level resources, networking, and addons.\n" +
	"Specify cluster.yaml with -f first; if you do not have one, generate a template with `kphase config default`.\n" +
	"cluster.hosts must include every master and the full identity of the first master.\n" +
	"After initialization, issue join credentials for other nodes with `kphase token create`:\n" +
	"worker credentials are issued by default; joining as a master requires `--role master` explicitly.\n" +
	"Join credentials are not persisted; bootstrap tokens are valid for 2 hours by default, with a hard cap of 24 hours."

func New(opts *options.GlobalOptions) *cobra.Command {
	var (
		forceInit     bool
		allowExisting bool
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a new cluster (must run on one master)",
		Long:  initLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cluster, err := loadInitCluster(opts)
			if err != nil {
				return err
			}
			// 一次未完成的 init 可能已经启动了 apiserver；命中持久化的安装
			// 进行中记录时，原命令应能直接续跑，不被“已有 apiserver 在监听”
			// 的前置检查挡住。记录是否真的匹配当前身份/配置由 Decide 严格
			// 校验，不匹配时会在那里明确拒绝。
			if !allowExisting && !installpkg.PendingInit(opts.Paths()) {
				if endpoint, reachable := reachableAPIServer(cmd.Context(), cluster); reachable {
					return fmt.Errorf("an existing apiserver is already reachable (%s): this host may belong to a running cluster; "+
						"use kphase join --token ... instead; pass --allow-existing-cluster to rebuild the cluster anyway", endpoint)
				}
			}
			result, ran, err := installopts.RunInstall(cmd, opts, cluster, nil, forceInit, installpkg.ActionInit, nil, nil)
			if err != nil {
				return err
			}
			if !ran {
				return nil
			}
			reporter := opts.ReporterOrDiscard()
			reporter.Infof("Cluster initialization complete (clusterID=%s); init does not create join credentials for other nodes.", result.ClusterID)
			reporter.Infof("To add nodes, run on this host:")
			reporter.Infof("  kphase token create                 # worker (default)")
			reporter.Infof("  kphase token create --role master   # control plane/master")
			return nil
		},
	}
	cmd.Flags().BoolVar(&forceInit, "force-init", false, "run init even if this host is installed or has leftover etcd data (disaster recovery only)")
	cmd.Flags().BoolVar(&allowExisting, "allow-existing-cluster", false, "skip the check that refuses init when an apiserver is already reachable (for rebuilding a cluster)")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.AllowAddressMismatchFlag|options.DryRunFlag|options.DataDirFlag))
}

// reachableAPIServer 检查配置中的 master 是否已有 apiserver 在监听。
func reachableAPIServer(ctx context.Context, cluster *clusterconfig.Cluster) (string, bool) {
	if cluster == nil {
		return "", false
	}
	for _, m := range cluster.Cluster.Hosts.Masters() {
		endpoint := net.JoinHostPort(m.Address, strconv.Itoa(cluster.APIServerPort()))
		dialer := &net.Dialer{Timeout: 2 * time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", endpoint)
		if err == nil {
			_ = conn.Close()
			return endpoint, true
		}
	}
	return "", false
}
