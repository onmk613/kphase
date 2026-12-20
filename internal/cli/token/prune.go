package token

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

const pruneLong = `Remove per-token entries from kube-public/cluster-info whose bootstrap token has expired or no longer exists.

Only jws-kubeconfig-* and jws-cluster-id-* entries in cluster-info are removed; the static kubeconfig,
kphase-cluster-id, and config digest fields are left unchanged.
Tokens that are not pruned remain valid credentials; expired bootstrap token Secrets are cleaned up
by the KCM token-cleaner (or by kphase token revoke).`

func newPrune(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Prune cluster-info entries for expired/invalid tokens",
		Long:  pruneLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token prune is only for initialized clusters (requires the admin kubeconfig from a master): %w", err)
			}
			res, err := jointoken.PruneExpired(cmd.Context(), client, time.Now(), opts.DryRun)
			if err != nil {
				return err
			}
			if len(res.TokenIDs) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "no expired/invalid token entries to prune")
				return nil
			}
			verb := "Pruned"
			if opts.DryRun {
				verb = "Would prune"
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s %d expired/invalid token cluster-info entries (%d keys): %s\n",
				verb, len(res.TokenIDs), res.Keys, strings.Join(res.TokenIDs, ", "))
			return nil
		},
	}
	return options.Add(cmd, opts, options.KubeconfigFlag|options.DryRunFlag|options.DataDirFlag)
}
