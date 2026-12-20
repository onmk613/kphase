package cli

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/bundle"
	"github.com/onmk613/kphase/internal/cli/cert"
	"github.com/onmk613/kphase/internal/cli/configcmd"
	"github.com/onmk613/kphase/internal/cli/etcd"
	"github.com/onmk613/kphase/internal/cli/initcmd"
	"github.com/onmk613/kphase/internal/cli/join"
	"github.com/onmk613/kphase/internal/cli/node"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/reset"
	"github.com/onmk613/kphase/internal/cli/status"
	"github.com/onmk613/kphase/internal/cli/token"
	"github.com/onmk613/kphase/internal/cli/version"
	_ "github.com/onmk613/kphase/internal/phase/builtin"
	"github.com/onmk613/kphase/internal/safepath"
)

func NewRootCmd() *cobra.Command {
	opts := options.Default()
	root := &cobra.Command{
		Use:               "kphase",
		Short:             "Install and operate Kubernetes clusters",
		SilenceUsage:      true,
		SilenceErrors:     true,
		DisableAutoGenTag: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// 1. 权限：带 requires-root 标记的命令必须以 root 运行，否则会在第一个
			//    写操作处得到与真实原因无关的错误。
			if err := options.CheckRoot(cmd); err != nil {
				return err
			}
			if opts.Verbose {
				opts.Reporter.SetVerbose(true)
			}
			switch opts.Output {
			case "", "table", "json", "yaml":
			default:
				return fmt.Errorf("unsupported --output %q: expected table, json or yaml", opts.Output)
			}

			opts.Reporter.SetProgressToStderr(opts.Output == "json" || opts.Output == "yaml")
			if opts.DataDir != "" {
				abs, err := filepath.Abs(opts.DataDir)
				if err != nil {
					return err
				}
				// --data-dir 是 reset --purge 会整体删除的目录：只拒绝 "/" 不够，
				// /etc、/home 这类手误也必须在动手前被拒绝。
				if err := safepath.AssertKphaseHome(abs); err != nil {
					return fmt.Errorf("--data-dir %s: %w", opts.DataDir, err)
				}
				opts.DataDir = abs
			}
			return nil
		},
	}

	options.AddPersistent(root, opts, options.VerboseFlag)

	root.AddCommand(
		version.New(opts),
		initcmd.New(opts),
		token.New(opts),
		join.New(opts),
		reset.New(opts),
		bundle.New(opts),
		node.New(opts),
		configcmd.New(opts),
		cert.New(opts),
		status.New(opts),
		etcd.New(opts),
	)

	options.SetupCommandGroups(root)
	return root
}
