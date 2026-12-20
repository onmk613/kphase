package token

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

func TestParseRoleDefaultsToWorkerAndMasterMustBeExplicit(t *testing.T) {
	role, err := parseRole("worker")
	if err != nil || role != clusterconfig.RoleWorker {
		t.Fatalf("worker: role=%s err=%v", role, err)
	}
	role, err = parseRole("master")
	if err != nil || role != clusterconfig.RoleMaster {
		t.Fatalf("master: role=%s err=%v", role, err)
	}
	if _, err := parseRole("etcd"); err == nil {
		t.Fatal("未知角色必须报错")
	}
}

func TestNormalizeTTL(t *testing.T) {
	if got, err := normalizeTTL(0); err != nil || got != constants.DefaultBootstrapTokenTTL {
		t.Fatalf("0 应回落默认值: %s %v", got, err)
	}
	if _, err := normalizeTTL(time.Nanosecond); err != nil {
		t.Fatalf("正数 TTL 应被接受: %v", err)
	}
	if _, err := normalizeTTL(constants.MaxBootstrapTokenTTL + time.Second); err == nil {
		t.Fatal("超过上限的 TTL 必须报错")
	}
	if _, err := normalizeTTL(-time.Second); err == nil {
		t.Fatal("负数 TTL 必须报错")
	}
}

func TestFormatJoinCommandWorkerAndMaster(t *testing.T) {
	material := &jointoken.Material{
		Role:         clusterconfig.RoleWorker,
		Token:        bootstrap.Token{ID: "abcdef", Secret: "0123456789abcdef"},
		CACertHashes: []string{"sha256:aaa", "sha256:bbb"},
	}
	worker := formatJoinCommand("10.0.0.1:6443", material, "/usr/local/kphase/cluster.yaml")
	for _, want := range []string{
		"kphase join 10.0.0.1:6443",
		"--token abcdef.0123456789abcdef",
		"--discovery-token-ca-cert-hash sha256:aaa",
		"--discovery-token-ca-cert-hash sha256:bbb",
		"-f /usr/local/kphase/cluster.yaml",
	} {
		if !strings.Contains(worker, want) {
			t.Errorf("worker 命令缺少 %q: %s", want, worker)
		}
	}
	if strings.Contains(worker, "--control-plane") || strings.Contains(worker, "--certificate-key") {
		t.Fatalf("worker 命令不应带控制面参数: %s", worker)
	}

	material.Role = clusterconfig.RoleMaster
	material.CertificateKey = []byte("0123456789abcdef0123456789abcdef")
	master := formatJoinCommand("10.0.0.1:6443", material, "/usr/local/kphase/cluster.yaml")
	for _, want := range []string{
		"--control-plane",
		"--certificate-key 3031323334353637383961626364656630313233343536373839616263646566",
	} {
		if !strings.Contains(master, want) {
			t.Errorf("master 命令缺少 %q: %s", want, master)
		}
	}
}

func TestFirstJoinEndpointPrefersExternal(t *testing.T) {
	cluster := clusterconfig.DefaultCluster()
	if got, want := firstJoinEndpoint(cluster), clusterconfig.DefaultHostAddress+":6443"; got != want {
		t.Fatalf("默认集群应打印带默认端口的 master，got %q want %q", got, want)
	}
	cluster.ControlPlane.ExternalEndpoints = []string{"k8s.example.com:6443"}
	if got := firstJoinEndpoint(cluster); got != "k8s.example.com:6443" {
		t.Fatalf("externalEndpoints 优先，got %q", got)
	}
	// LB 端口可以不是 6443；endpoint 里的端口必须原样带进 join 命令。
	cluster.ControlPlane.ExternalEndpoints = []string{"https://vip.example.com:16443"}
	if got := firstJoinEndpoint(cluster); got != "vip.example.com:16443" {
		t.Fatalf("externalEndpoints 的端口必须保留，got %q", got)
	}
	// 缺端口时补齐 6443，避免命令看起来像在用别的端口。
	cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com"}
	if got := firstJoinEndpoint(cluster); got != "vip.example.com:6443" {
		t.Fatalf("缺端口应按 6443 补齐，got %q", got)
	}
	// 配置了自定义 apiserver 端口后，兜底 master 地址也要带这个端口。
	cluster.ControlPlane.ExternalEndpoints = nil
	cluster.ControlPlane.APIServer.Port = 16443
	if got, want := firstJoinEndpoint(cluster), clusterconfig.DefaultHostAddress+":16443"; got != want {
		t.Fatalf("自定义端口未进入 join 命令，got %q want %q", got, want)
	}
	if got := firstJoinEndpoint(nil); got != "" {
		t.Fatalf("nil 集群应返回空，got %q", got)
	}
}

// TestRevokeDryRun 固定：--dry-run 只打印计划，不需要集群。
func TestRevokeDryRun(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	var out bytes.Buffer
	cmd := newRevoke(opts, utils.NewClusterClient)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"abcdef", "--dry-run"})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("dry-run revoke: %v", err)
	}
	if !strings.Contains(out.String(), "abcdef") || !strings.Contains(out.String(), "dry-run") {
		t.Fatalf("dry-run 应打印撤销计划: %s", out.String())
	}
}

// TestRevokeReportsMissingToken 固定：令牌不存在时给出清晰的"不存在"错误。
func TestRevokeReportsMissingToken(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	client := fake.NewSimpleClientset()
	cmd := newRevoke(opts, func(*options.GlobalOptions) (kubernetes.Interface, error) { return client, nil })
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"abcdef"})
	err := cmd.ExecuteContext(context.Background())
	if !errors.Is(err, jointoken.ErrTokenNotFound) || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("应报告令牌不存在，实际 %v", err)
	}
}

func TestCreateHasNoNodeBindingFlags(t *testing.T) {
	cmd := newCreate(options.Default(), nil)
	for _, name := range []string{"for-node", "for-address", "for-roles", "for-node-name", "for-label", "for-taint"} {
		if flag := cmd.Flags().Lookup(name); flag != nil {
			t.Fatalf("token create 不再接受 --%s", name)
		}
	}
	for _, name := range []string{"role", "ttl"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("token create 应保留 --%s", name)
		}
	}
}
