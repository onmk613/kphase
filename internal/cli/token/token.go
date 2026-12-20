package token

import (
	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
)

// clusterClientFunc 构造集群客户端。生产使用 utils.NewClusterClient；
// 命令组通过参数接收它，调用方可以传入替代实现，不需要改包级变量。
type clusterClientFunc func(*options.GlobalOptions) (kubernetes.Interface, error)

// New 返回 `kphase token` 命令组。
func New(opts *options.GlobalOptions) *cobra.Command {
	return newWithClient(opts, utils.NewClusterClient)
}

func newWithClient(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	return utils.Group(
		"token",
		"Issue or revoke credentials for other nodes to join the cluster",
		"kphase token create",
		newCreate(opts, newClient),
		newRevoke(opts, newClient),
		newPrune(opts, newClient),
	)
}
