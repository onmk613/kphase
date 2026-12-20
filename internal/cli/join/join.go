package join

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/cli/installopts"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/clusterops"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	installpkg "github.com/onmk613/kphase/internal/install"
	"github.com/onmk613/kphase/internal/join/certs"
)

// joinLong 是 `kphase join` 的帮助说明。
const joinLong = `Install this node as a joining member.

Before joining, this host must have a cluster.yaml (-f or the default path). Masters must be declared in
cluster.hosts in advance with the master role; workers may be unregistered:
  kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
    --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
    --name w1 --address 10.0.0.21

An existing worker host is matched by --name/--address or by a local address; if neither is given and no
address matches, a default worker identity is generated from the local hostname and the first candidate
address. Role, nodeName, labels, taints, etc. come only from cluster.yaml; join no longer accepts flags
that override these values.

Joining as a master also requires --control-plane and --certificate-key to decrypt kube-system/kphase-certs.
Bootstrap tokens are valid for 2 hours by default (hard cap 24 hours); after expiry, run
kphase token create again on a master.`

// New 返回 `kphase join` 命令（以加入者身份安装本机）。
func New(opts *options.GlobalOptions) *cobra.Command {
	var (
		token              string
		tokenFile          string
		caCertHashes       []string
		skipCAVerify       bool
		controlPlane       bool
		certificateKey     string
		certificateKeyFile string
		replacePKI         bool
		id                 identityFlags
	)
	cmd := &cobra.Command{
		Use:   "join [api-server-endpoint]",
		Short: "Install this node as a joining member",
		Long:  joinLong,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			endpoint := ""
			if len(args) == 1 {
				endpoint = strings.TrimSpace(args[0])
			}

			if token != "" && tokenFile != "" {
				return fmt.Errorf("only one of --token and --token-file may be given")
			}
			if certificateKey != "" && certificateKeyFile != "" {
				return fmt.Errorf("only one of --certificate-key and --certificate-key-file may be given")
			}
			if token == "" && tokenFile != "" {
				data, err := os.ReadFile(tokenFile)
				if err != nil {
					return fmt.Errorf("failed to read --token-file %s: %w", tokenFile, err)
				}
				token = strings.TrimSpace(string(data))
			}
			if certificateKey == "" && certificateKeyFile != "" {
				data, err := os.ReadFile(certificateKeyFile)
				if err != nil {
					return fmt.Errorf("failed to read --certificate-key-file %s: %w", certificateKeyFile, err)
				}
				certificateKey = strings.TrimSpace(string(data))
			}
			if token == "" {
				return fmt.Errorf("joining the cluster requires --token or --token-file; " +
					"if this is the first master, run kphase init first")
			}
			join, err := buildJoinSecret(token, endpoint, caCertHashes, skipCAVerify, controlPlane, certificateKey)
			if err != nil {
				return err
			}
			if name := strings.TrimSpace(id.name); name != "" && opts.Node != "" && opts.Node != name {
				return fmt.Errorf("--node %q and --name %q do not match", opts.Node, name)
			}
			cluster, err := loadClusterForJoin(opts, join, id)
			if err != nil {
				return err
			}
			if skipCAVerify && opts.Reporter != nil {
				opts.Reporter.Warnf("Skipped --discovery-token-ca-cert-hash verification: the first hop relies only on the JWS and is vulnerable to man-in-the-middle attacks")
			}
			_, _, err = installopts.RunInstall(cmd, opts, cluster, join, false, installpkg.ActionJoin, nil,
				func(io *installpkg.Options) error {
					io.ReplacePKI = replacePKI
					io.PreferredEndpoint = endpoint
					return nil
				})
			if err != nil {
				return err
			}
			if controlPlane && !opts.DryRun {
				// master join 成功后把本机合并进集群 topology；这样之后在任意
				// master 上 token create 都能拿到完整 master 列表。
				if client, clientErr := utils.InstallClient(opts); clientErr != nil {
					opts.ReporterOrDiscard().Warnf("The master has joined, but reading the admin credential failed; topology was not updated: %v", clientErr)
				} else if topoErr := clusterops.PublishTopology(cmd.Context(), client, cluster); topoErr != nil {
					opts.ReporterOrDiscard().Warnf("The master has joined, but updating the cluster topology failed: %v; run node repair on this host to retry", topoErr)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "bootstrap token in the form <6-char id>.<16-char secret>")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "read the bootstrap token from a file (keeps it out of argv//proc)")
	cmd.Flags().StringSliceVar(&caCertHashes, "discovery-token-ca-cert-hash", nil,
		"CA public key pin in the form sha256:<hex>; repeatable")
	cmd.Flags().BoolVar(&skipCAVerify, "discovery-token-unsafe-skip-ca-verification", false,
		"skip CA pin verification (not recommended; use only when the hash cannot be obtained in advance)")
	cmd.Flags().BoolVar(&controlPlane, "control-plane", false, "join as a master/control plane node")
	cmd.Flags().StringVar(&certificateKey, "certificate-key", "", "master certificate bundle decryption key (64 hex characters)")
	cmd.Flags().StringVar(&certificateKeyFile, "certificate-key-file", "", "read the certificate-key from a file (keeps it out of argv//proc)")
	cmd.Flags().BoolVar(&replacePKI, "replace-pki", false, "allow the cluster certificate bundle to overwrite an existing, different CA private key on this host")
	cmd.Flags().StringVar(&id.name, "name", "", "Host.Name configuration identity for a worker not registered in cluster.hosts")
	cmd.Flags().StringVar(&id.address, "address", "", "node address of a worker not registered in cluster.hosts")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.AllowAddressMismatchFlag|options.DryRunFlag|options.WaitFlag|options.DataDirFlag))
}

// buildJoinSecret 把命令行参数转成 JoinSecret。
func buildJoinSecret(rawToken, endpoint string, hashes []string, skipCAVerify, controlPlane bool, certificateKey string) (*clusterconfig.JoinSecret, error) {
	token, err := bootstrap.ParseToken(strings.TrimSpace(rawToken))
	if err != nil {
		return nil, fmt.Errorf("invalid --token: %w", err)
	}
	role := clusterconfig.RoleWorker
	if controlPlane {
		role = clusterconfig.RoleMaster
	}
	key, err := normalizeCertificateKey(certificateKey)
	if err != nil {
		return nil, err
	}
	switch {
	case role == clusterconfig.RoleMaster && key == "":
		return nil, fmt.Errorf("joining as a master requires --certificate-key (64 hex characters)")
	case role == clusterconfig.RoleWorker && key != "":
		return nil, fmt.Errorf("joining as a worker cannot use --certificate-key: only a master needs to decrypt the certificate bundle")
	}
	if len(hashes) == 0 && !skipCAVerify {
		return nil, fmt.Errorf("either --discovery-token-ca-cert-hash must be provided, " +
			"or --discovery-token-unsafe-skip-ca-verification must be set explicitly")
	}
	for i, h := range hashes {
		h = strings.TrimSpace(h)
		if !strings.HasPrefix(strings.ToLower(h), "sha256:") {
			return nil, fmt.Errorf("--discovery-token-ca-cert-hash must be in sha256:<hex> format; entry %d is %q", i+1, h)
		}
		hashes[i] = h
	}
	if strings.HasPrefix(strings.ToLower(endpoint), "http://") {
		return nil, fmt.Errorf("refusing to join via plaintext http:// endpoint %q: the bootstrap token would be sent in plaintext", endpoint)
	}
	join := &clusterconfig.JoinSecret{
		Role:           role,
		Token:          token.String(),
		CertificateKey: key,
		CACertHashes:   hashes,
	}
	if endpoint != "" {
		join.DiscoveryEndpoints = []string{endpoint}
	}
	return join, nil
}

// normalizeCertificateKey 把 hex certificate-key 转成 JoinSecret 使用的 base64。
func normalizeCertificateKey(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if b, err := hex.DecodeString(raw); err == nil && len(b) == certs.KeySize {
		return base64.StdEncoding.EncodeToString(b), nil
	}
	return "", fmt.Errorf("--certificate-key must be %d hex characters", certs.KeySize*2)
}
