package etcd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/etcdbackup"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/systemd"
)

// Deps 是命令层的全部外部依赖。
// 命令组通过参数接收它：生产入口使用 defaultDeps()，调用方可以传入替代实现。
type Deps struct {
	// UtlPath 定位 etcdutl（EtcdUtl.Path 为空时）。
	UtlPath func(binDir string) (string, error)
	// Runner 执行 etcdutl。
	Runner func() execx.Runner
	// Store 落盘快照/meta。
	Store func() etcdbackup.Store
	// FS 改名 etcd 数据目录。
	FS func() etcdbackup.FileSystem
	// Services 执行 systemctl。
	Services func() etcdbackup.ServiceManager
	// Health 探测 etcd /health 与 apiserver /readyz。
	Health func() controlplane.HealthChecker
	// Client 构造 etcd 快照客户端。
	Client etcdbackup.ClientFactory
	// CheckPKI 检查 etcd 客户端三件套。
	CheckPKI func(files etcd.TLSFiles) error
}

// defaultDeps 返回生产环境的外部依赖。
func defaultDeps() Deps {
	return Deps{
		UtlPath:  etcdbackup.ResolveEtcdUtl,
		Runner:   execx.Default,
		Store:    etcdbackup.NewOSStore,
		FS:       etcdbackup.NewOSFileSystem,
		Services: func() etcdbackup.ServiceManager { return systemd.DefaultManager() },
		Health:   func() controlplane.HealthChecker { return controlplane.NewHTTPChecker() },
		Client:   etcdbackup.NewClientV3,
		CheckPKI: etcdbackup.CheckPKI,
	}
}

// printPlan 渲染 dry-run 的步骤清单。进度消息走 Reporter（--output json 时在 stderr），
// 这里再把清单作为命令正文输出一次，让 --output json 也能拿到可机器读取的 plan。
func printPlan(w io.Writer, plan []string) error {
	_, err := fmt.Fprintln(w, "dry-run: would perform the following steps")
	if err != nil {
		return err
	}
	for _, s := range plan {
		if _, err := fmt.Fprintf(w, "  - %s\n", s); err != nil {
			return err
		}
	}
	return nil
}

// New 返回 `kphase etcd` 命令组。
func New(opts *options.GlobalOptions) *cobra.Command {
	return newWithDeps(opts, defaultDeps())
}

func newWithDeps(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	snapshot := utils.Group("snapshot", "Create, verify, and restore stacked etcd snapshots",
		"kphase etcd snapshot create <file>",
		newCreateCmd(opts, deps),
		newVerifyCmd(opts, deps),
		newRestoreCmd(opts, deps),
	)
	return utils.Group("etcd", "Back up and restore stacked etcd (snapshot create/verify/restore)",
		"kphase etcd snapshot create <file>", snapshot)
}
