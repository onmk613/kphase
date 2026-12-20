package token

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

// revokeLong 是 `kphase token revoke` 的帮助说明。
const revokeLong = `Revoke a bootstrap token: delete the kube-system/bootstrap-token-<id> Secret and clean up the per-token keys
that belong to it in kube-public/cluster-info.

<token-id> is the 6-character id of a token "<id>.<secret>" (for example abcdef); the full token is also accepted.
Requires the admin kubeconfig from a master (or --kubeconfig). Returns a non-zero exit code if the token does not exist.`

func newRevoke(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "revoke <token-id>",
		Short: "Revoke a bootstrap token",
		Long:  revokeLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.DryRun {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Would revoke bootstrap token %s: delete kube-system/bootstrap-token-<id> and clean its signatures from cluster-info (dry-run; nothing executed)\n", args[0])
				return nil
			}
			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token revoke is only for initialized clusters (requires the admin kubeconfig from a master): %w", err)
			}
			if err := jointoken.Revoke(cmd.Context(), client, args[0]); err != nil {
				if errors.Is(err, jointoken.ErrTokenNotFound) {
					return fmt.Errorf("%w; check the token id (the first 6 characters of --token in the join command printed by kphase token create)", err)
				}
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Revoked bootstrap token %s\n", args[0])
			return nil
		},
	}
	return options.Add(cmd, opts, options.KubeconfigFlag|options.DryRunFlag|options.DataDirFlag)
}
