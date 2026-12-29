package kubeconfig

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	kubeconfigpkg "github.com/onmk613/kphase/internal/kubeconfig"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/pki"
	"github.com/onmk613/kphase/internal/util/output"
)

func testCluster() *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(c)
	return c
}

func testContext(t *testing.T, cluster *clusterconfig.Cluster, node string) *phase.Context {
	t.Helper()
	host, _ := cluster.Cluster.Hosts.FindHost(node)
	return &phase.Context{
		Cluster: cluster,
		Host:    host,
		Paths:   constants.Paths{Root: t.TempDir()},
		Release: "v1.31.4-kp.1",
		Report:  output.Discard(),
		Now:     func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

// prepareCA 运行 certs phase，确保 CA 存在。
func prepareCA(t *testing.T, c *phase.Context) {
	t.Helper()
	ca, err := pki.NewCA("kubernetes-ca", pki.RSA2048, constants.DefaultCATTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.WriteToDisk(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
}

func TestMasterCreatesUserKubeconfigSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	link := filepath.Join(home, ".kube", "config")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("~/.kube/config 未创建: %v", err)
	}
	if target != c.Paths.KubeconfigPath(constants.AdminKubeconfigName) {
		t.Fatalf("软链目标 = %s", target)
	}
	if done, err := (&Phase{}).Check(context.Background(), c); err != nil || !done {
		t.Fatalf("Check after Run: done=%v err=%v", done, err)
	}
}

func TestDedicatedMasterHasNoKubeletKubeconfig(t *testing.T) {
	cluster := testCluster()
	cluster.Cluster.Hosts[0].Roles = []clusterconfig.Role{clusterconfig.RoleMaster}
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath(constants.KubeletKubeconfigName)); !os.IsNotExist(err) {
		t.Fatalf("纯控制面 master 不应生成 kubelet.conf，err=%v", err)
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath(constants.AdminKubeconfigName)); err != nil {
		t.Fatalf("admin.conf 应存在: %v", err)
	}
}

func TestAppliesEverywhere(t *testing.T) {
	cluster := testCluster()
	for _, node := range []string{"m1", "w1"} {
		c := testContext(t, cluster, node)
		if !(&Phase{}).Applies(c) {
			t.Fatalf("%s 必须有 kubeconfig", node)
		}
	}
}

func TestMasterKubeconfigs(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()

	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("fresh master must not report the phase as done")
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err = (&Phase{}).Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("Check after Run: done=%v err=%v", done, err)
	}

	// 每个文件都是 0600，且都指向本机 127.0.0.1:6443。
	wantConfs := map[string]string{
		constants.AdminKubeconfigName:             constants.UserAdmin,
		constants.SuperAdminKubeconfigName:        constants.UserSuperAdmin,
		constants.ControllerManagerKubeconfigName: constants.UserControllerManager,
		constants.SchedulerKubeconfigName:         constants.UserScheduler,
		constants.KubeletKubeconfigName:           "system:node:m1",
	}
	for conf, user := range wantConfs {
		path := c.Paths.KubeconfigPath(conf)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("%s 未生成: %v", conf, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s 权限 %04o，期望 0600", conf, info.Mode().Perm())
		}
		cfg, err := loadKubeconfig(t, path)
		if err != nil {
			t.Fatalf("%s: %v", conf, err)
		}
		if cfg.server != "https://127.0.0.1:6443" {
			t.Errorf("%s server = %s", conf, cfg.server)
		}
		if cfg.user != user {
			t.Errorf("%s user = %s, want %s", conf, cfg.user, user)
		}
	}

	// 身份分组必须正确：admin 走 RBAC（可撤销），super-admin 走 system:masters。
	assertSubject(t, c.Paths.CertPath(constants.AdminClientCertName), constants.UserAdmin, []string{constants.GroupClusterAdmins})
	assertSubject(t, c.Paths.CertPath(constants.SuperAdminClientCertName), constants.UserSuperAdmin, []string{constants.GroupSystemMasters})
	assertSubject(t, c.Paths.CertPath(constants.KubeletClientCertName), "system:node:m1", []string{constants.GroupSystemNodes})
	assertSubject(t, c.Paths.CertPath(constants.ControllerManagerClientCertName), constants.UserControllerManager, nil)
	assertSubject(t, c.Paths.CertPath(constants.SchedulerClientCertName), constants.UserScheduler, nil)

	// 客户端证书私钥 0600、证书 0644。
	assertMode(t, c.Paths.CertPath(constants.AdminClientKeyName), 0o600)
	assertMode(t, c.Paths.CertPath(constants.AdminClientCertName), 0o644)
}

// TestCustomAPIServerPortInKubeconfigs 固定 apiServer.port 进入 master 的
// 本机 kubeconfig 与 worker 的 bootstrap kubeconfig。
func TestCustomAPIServerPortInKubeconfigs(t *testing.T) {
	cluster := testCluster()
	cluster.ControlPlane.APIServer.Port = 16443

	master := testContext(t, cluster, "m1")
	prepareCA(t, master)
	if err := (&Phase{}).Run(context.Background(), master); err != nil {
		t.Fatalf("master Run: %v", err)
	}
	admin, err := loadKubeconfig(t, master.Paths.KubeconfigPath(constants.AdminKubeconfigName))
	if err != nil {
		t.Fatal(err)
	}
	if admin.server != "https://127.0.0.1:16443" {
		t.Fatalf("admin.conf server = %q, want https://127.0.0.1:16443", admin.server)
	}

	worker := testContext(t, cluster, "w1")
	prepareCA(t, worker)
	worker.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "abcdef.0123456789abcdef"}
	if err := (&Phase{}).Run(context.Background(), worker); err != nil {
		t.Fatalf("worker Run: %v", err)
	}
	boot, err := loadKubeconfig(t, worker.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := boot.server, "https://10.0.0.1:16443"; got != want {
		t.Fatalf("bootstrap-kubelet.conf server = %q, want %q", got, want)
	}
}

func TestWorkerOnlyGetsBootstrapKubeconfig(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	c.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "abcdef.0123456789abcdef"}
	ctx := context.Background()

	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	bootPath := c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
	if _, err := os.Stat(bootPath); err != nil {
		t.Fatalf("worker 缺少 bootstrap-kubelet.conf: %v", err)
	}
	cfg, err := loadKubeconfig(t, bootPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.user != constants.UserKubeletBootstrap {
		t.Fatalf("bootstrap user = %s", cfg.user)
	}
	if cfg.token != "abcdef.0123456789abcdef" {
		t.Fatalf("bootstrap token = %q", cfg.token)
	}
	// worker 不应该拿到管理员凭据，也不应该有本机签发的客户端证书。
	for _, conf := range []string{constants.AdminKubeconfigName, constants.SuperAdminKubeconfigName, constants.KubeletKubeconfigName} {
		if _, err := os.Stat(c.Paths.KubeconfigPath(conf)); !os.IsNotExist(err) {
			t.Errorf("worker 不应生成 %s", conf)
		}
	}
	for _, cert := range []string{constants.KubeletClientCertName} {
		if _, err := os.Stat(c.Paths.CertPath(cert)); !os.IsNotExist(err) {
			t.Errorf("worker 不应持有本机签发的 %s", cert)
		}
	}
	// 引导地址必须是可直连的集群入口（controlPlane.endpoint 或第一台 master），不能是
	// 127.0.0.1：worker 在拿到 kubelet.conf 之前本机没有 API 入口。
	if cfg.server == "" || strings.Contains(cfg.server, "127.0.0.1") {
		t.Fatalf("worker 的 bootstrap 地址不能是回环：%q", cfg.server)
	}
	if !strings.HasPrefix(cfg.server, "https://") {
		t.Fatalf("bootstrap 地址必须是 https：%q", cfg.server)
	}

	// 已存在 bootstrap 文件即视为完成。
	done, err := (&Phase{}).Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("Check(done=%v err=%v)", done, err)
	}
}

func TestWorkerWithoutJoinTokenFails(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	err := (&Phase{}).Run(context.Background(), c)
	if err == nil {
		t.Fatal("缺少 bootstrap token 时必须报错")
	}
	if !contains(err.Error(), "--token") {
		t.Fatalf("错误信息应提示 --token: %v", err)
	}
}

func TestMissingCAIsReported(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	err := (&Phase{}).Run(context.Background(), c)
	if err == nil {
		t.Fatal("缺少 CA 时必须报错")
	}
	if !contains(err.Error(), "certs") {
		t.Fatalf("错误信息应提示先执行 certs phase: %v", err)
	}
}

func TestRunIsIdempotentAndKeepsCredentials(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatal(err)
	}
	certBefore, err := os.ReadFile(c.Paths.CertPath(constants.AdminClientCertName))
	if err != nil {
		t.Fatal(err)
	}
	confBefore, err := os.ReadFile(c.Paths.KubeconfigPath(constants.AdminKubeconfigName))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	certAfter, _ := os.ReadFile(c.Paths.CertPath(constants.AdminClientCertName))
	if string(certBefore) != string(certAfter) {
		t.Fatal("重复执行不得重签客户端证书")
	}
	confAfter, _ := os.ReadFile(c.Paths.KubeconfigPath(constants.AdminKubeconfigName))
	if string(confBefore) != string(confAfter) {
		t.Fatal("重复执行不得改变 kubeconfig 内容")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	c.DryRun = true
	p := &Phase{}
	reg := phase.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	if _, err := phase.NewRunner(reg, nil).Run(context.Background(), c, phase.Options{}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath(constants.AdminKubeconfigName)); !os.IsNotExist(err) {
		t.Fatal("dry-run 不得写文件")
	}
	if _, err := os.Stat(c.Paths.CertPath(constants.AdminClientCertName)); !os.IsNotExist(err) {
		t.Fatal("dry-run 不得签发证书")
	}
}

type parsedKubeconfig struct {
	server string
	user   string
	token  string
}

func kubeconfigLoad(path string) (parsedKubeconfig, error) {
	cfg, err := kubeconfigpkg.Load(path)
	if err != nil {
		return parsedKubeconfig{}, err
	}
	ctx := cfg.Contexts[cfg.CurrentContext]
	if ctx == nil {
		return parsedKubeconfig{}, fmt.Errorf("%s: 没有当前上下文", path)
	}
	out := parsedKubeconfig{user: ctx.AuthInfo}
	if cluster := cfg.Clusters[ctx.Cluster]; cluster != nil {
		out.server = cluster.Server
	}
	if ai := cfg.AuthInfos[ctx.AuthInfo]; ai != nil {
		out.token = ai.Token
	}
	return out, nil
}

func loadKubeconfig(t *testing.T, path string) (parsedKubeconfig, error) {
	t.Helper()
	return kubeconfigLoad(path)
}

func assertSubject(t *testing.T, certPath, cn string, groups []string) {
	t.Helper()
	cert := readCert(t, certPath)
	if cert.Subject.CommonName != cn {
		t.Errorf("%s CN = %s, want %s", certPath, cert.Subject.CommonName, cn)
	}
	if len(groups) != len(cert.Subject.Organization) {
		t.Fatalf("%s O = %v, want %v", certPath, cert.Subject.Organization, groups)
	}
	for i, g := range groups {
		if cert.Subject.Organization[i] != g {
			t.Errorf("%s O[%d] = %s, want %s", certPath, i, cert.Subject.Organization[i], g)
		}
	}
	// 客户端证书必须能用于客户端认证。
	ok := false
	for _, u := range cert.ExtKeyUsage {
		if u == x509.ExtKeyUsageClientAuth {
			ok = true
		}
	}
	if !ok {
		t.Errorf("%s 缺少 clientAuth 用途", certPath)
	}
}

func assertMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if info.Mode().Perm() != mode {
		t.Errorf("%s 权限 %04o，期望 %04o", path, info.Mode().Perm(), mode)
	}
}

func readCert(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s 不是 PEM", path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("解析 %s: %v", path, err)
	}
	return cert
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestCheckDetectsServerDriftAndRunRepairs(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	adminPath := c.Paths.KubeconfigPath(constants.AdminKubeconfigName)
	cfg, err := kubeconfigpkg.Load(adminPath)
	if err != nil {
		t.Fatal(err)
	}
	cur := cfg.Contexts[cfg.CurrentContext]
	if cur == nil || cfg.Clusters[cur.Cluster] == nil {
		t.Fatal("admin.conf 缺少当前上下文")
	}
	cfg.Clusters[cur.Cluster].Server = "https://wrong.example.com:6443"
	if err := kubeconfigpkg.WriteToFile(adminPath, cfg); err != nil {
		t.Fatal(err)
	}
	done, err := (&Phase{}).Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("server 漂移后 Check 必须为 false")
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("repair Run: %v", err)
	}
	cfg, err = kubeconfigpkg.Load(adminPath)
	if err != nil {
		t.Fatal(err)
	}
	ctxCfg := cfg.Contexts[cfg.CurrentContext]
	if ctxCfg == nil {
		t.Fatal("missing current context")
	}
	if got := cfg.Clusters[ctxCfg.Cluster].Server; got == "https://wrong.example.com:6443" {
		t.Fatalf("Run 未修复 server 漂移: %q", got)
	}
}

// TestCheckRejectsInsecureModeAndFakeIdentityName 固定 P2-14：Check 不能只看
// context.AuthInfo 的名字。kubeconfig 权限过宽或用户条目换成另一张证书时，
// repair 必须重跑，而不是把错误身份当成已完成。
func TestCheckRejectsInsecureModeAndFakeIdentityName(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	adminPath := c.Paths.KubeconfigPath(constants.AdminKubeconfigName)
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("初始 Check = (%v,%v)", done, err)
	}
	if err := os.Chmod(adminPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("kubeconfig 0644 必须被判未收敛: done=%v err=%v", done, err)
	}
	if err := os.Chmod(adminPath, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := kubeconfigpkg.Load(adminPath)
	if err != nil {
		t.Fatal(err)
	}
	current := cfg.Contexts[cfg.CurrentContext]
	if current == nil {
		t.Fatal("admin.conf 缺少当前上下文")
	}
	// 换一个存在的证书路径但保留 AuthInfo 条目名：旧 Check 会误判已完成。
	auth := cfg.AuthInfos[current.AuthInfo]
	if auth == nil {
		t.Fatalf("缺少 authInfo %q", current.AuthInfo)
	}
	auth.ClientCertificate = c.Paths.CertPath(constants.ControllerManagerClientCertName)
	if err := kubeconfigpkg.WriteToFile(adminPath, cfg); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("AuthInfo 名相同但证书 CN 不同，Check 必须为 false: done=%v err=%v", done, err)
	}
}

func TestMasterKubeletUsesNodeName(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	c.Host.NodeName = "m1.example.com"
	c.NodeNameValue = "m1.example.com"
	prepareCA(t, c)
	if err := (&Phase{}).Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	cfg, err := loadKubeconfig(t, c.Paths.KubeconfigPath(constants.KubeletKubeconfigName))
	if err != nil {
		t.Fatalf("kubelet.conf: %v", err)
	}
	if cfg.user != "system:node:m1.example.com" {
		t.Fatalf("kubelet.conf user = %q, want system:node:m1.example.com", cfg.user)
	}
	assertSubject(t, c.Paths.CertPath(constants.KubeletClientCertName), "system:node:m1.example.com", []string{constants.GroupSystemNodes})
}

func TestBootstrapUsesConfiguredEndpoint(t *testing.T) {
	cluster := testCluster()
	cluster.ControlPlane.Endpoint = "https://vip.example.com:6443"
	c := testContext(t, cluster, "w1")
	if got := serverForBootstrap(c); got != "https://vip.example.com:6443" {
		t.Fatalf("serverForBootstrap = %q，期望 controlPlane.endpoint", got)
	}
}

// TestStaleBootstrapTokenIsDetected 固定：bootstrap-kubelet.conf 存在、user/server
// 都对，但令牌是上一次 join 的——Check 必须报告未完成，Run 用新令牌重写。
func TestStaleBootstrapTokenIsDetected(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	ctx := context.Background()
	c.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "abcdef.0123456789abcdef"}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("本次 join 的令牌：Check = (%v,%v)，期望 (true,nil)", done, err)
	}

	// 下一次 join 换了令牌：旧文件不能算完成。
	c.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "ffffff.0123456789abcdef"}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("令牌已换代：Check = (%v,%v)，期望 (false,nil)", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run with new token: %v", err)
	}
	boot, err := loadKubeconfig(t, c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName))
	if err != nil {
		t.Fatal(err)
	}
	if boot.token != "ffffff.0123456789abcdef" {
		t.Fatalf("bootstrap-kubelet.conf 应重写为新令牌，实际 %q", boot.token)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("重写后 Check = (%v,%v)，期望 (true,nil)", done, err)
	}

	// 非 join 流程（JoinSecret 为 nil）没有期望令牌，不比较。
	c.JoinSecret = nil
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("无 JoinSecret 时 Check = (%v,%v)，期望 (true,nil)", done, err)
	}
}

// TestWorkerCheckFailsWhileBootstrapFileRemains 固定 P2-14：kubelet.conf 已
// 正确写入但 bootstrap-kubelet.conf 仍在时，Check 不能报完成；否则清理失败
// 只 Warn 后，后续 node repair 永远不会再尝试删除明文 join token。
func TestWorkerCheckFailsWhileBootstrapFileRemains(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	c.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "abcdef.0123456789abcdef"}
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ca, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(pki.CertConfig{
		CommonName: "system:node:w1", Organizations: []string{constants.GroupSystemNodes}, Usages: pki.UsageClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := c.Paths.CertPath(constants.KubeletClientCertName), c.Paths.CertPath(constants.KubeletClientKeyName)
	if err := pki.WriteCertAndKey(certPath, keyPath, issued.Cert, issued.Key); err != nil {
		t.Fatal(err)
	}
	if err := kubeconfigpkg.WriteToFile(c.Paths.KubeconfigPath(constants.KubeletKubeconfigName),
		kubeconfigpkg.Build(kubeconfigpkg.Config{
			User: "system:node:w1", Server: "https://127.0.0.1:6443",
			ClientCertPath: certPath, ClientKeyPath: keyPath, CACertPath: c.Paths.CertPath(constants.CACertName),
		})); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("bootstrap 文件仍在时 Check 必须为 false: done=%v err=%v", done, err)
	}
	if err := os.Remove(c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("bootstrap 清理完成且 kubelet.conf 正确后 Check 应为 true: done=%v err=%v", done, err)
	}
}

// writeEmbeddedWorkerKubeletConf 写入 TLS Bootstrap 完成后的 kubelet.conf：
// kubelet 会把客户端证书与私钥以 base64 内嵌进 kubeconfig（而不是引用文件）。
func writeEmbeddedWorkerKubeletConf(t *testing.T, c *phase.Context, cert *x509.Certificate, key any) {
	t.Helper()
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certPEM := pki.EncodeCertPEM(cert)
	name := "system:node:" + c.NodeName()
	cfg := clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			kubeconfigpkg.ClusterName: {
				Server:               serverForBootstrap(c),
				CertificateAuthority: c.Paths.CertPath(constants.CACertName),
			},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			name: {ClientCertificateData: certPEM, ClientKeyData: keyPEM},
		},
		Contexts: map[string]*clientcmdapi.Context{
			name + "@" + kubeconfigpkg.ClusterName: {Cluster: kubeconfigpkg.ClusterName, AuthInfo: name},
		},
		CurrentContext: name + "@" + kubeconfigpkg.ClusterName,
	}
	if err := kubeconfigpkg.WriteToFile(c.Paths.KubeconfigPath(constants.KubeletKubeconfigName), cfg); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerRepairCleansLeftoverBootstrapWithoutTokenOrCAKey 固定 B：
// kubelet.conf 已由 TLS Bootstrap 写成正确身份时，残留 bootstrap-kubelet.conf
// 只需直接删除；node repair 不提供 JoinSecret、worker 也没有 CA 私钥。
func TestWorkerRepairCleansLeftoverBootstrapWithoutTokenOrCAKey(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	ctx := context.Background()
	c.JoinSecret = &clusterconfig.JoinSecret{Role: clusterconfig.RoleWorker, Token: "abcdef.0123456789abcdef"}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("worker join kubeconfig Run: %v", err)
	}
	ca, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(pki.CertConfig{
		CommonName: "system:node:w1", Organizations: []string{constants.GroupSystemNodes}, Usages: pki.UsageClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeEmbeddedWorkerKubeletConf(t, c, issued.Cert, issued.Key)
	// 真实 worker 没有 CA 私钥；这里删掉它，证明清理只需要 CA 证书。
	if err := os.Remove(c.Paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
	// node repair 不携带 JoinSecret / --token。
	c.JoinSecret = nil

	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("bootstrap 文件仍在时 Check 必须为 false: done=%v err=%v", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("worker repair without a token must clean the leftover bootstrap file: %v", err)
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)); !os.IsNotExist(err) {
		t.Fatalf("bootstrap-kubelet.conf should be removed: err=%v", err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("cleanup must converge without CA private key: done=%v err=%v", done, err)
	}
	// 没有 bootstrap 文件、也没有 token 的再次 repair 仍应幂等成功。
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("idempotent worker repair without a token: %v", err)
	}
}

// TestWorkerCheckValidatesIssuerWithoutCAKey 固定 C 的 worker 侧：
// worker 只有 CA 证书、没有 CA 私钥，也要能发现 kubelet.conf 的证书不是当前 CA 签发的。
func TestWorkerCheckValidatesIssuerWithoutCAKey(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "w1")
	prepareCA(t, c)
	ctx := context.Background()
	ca, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue(pki.CertConfig{
		CommonName: "system:node:w1", Organizations: []string{constants.GroupSystemNodes}, Usages: pki.UsageClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeEmbeddedWorkerKubeletConf(t, c, issued.Cert, issued.Key)
	if err := os.Remove(c.Paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("issuer matches the CA cert (no CA key needed): done=%v err=%v", done, err)
	}
	// 只替换 CA 证书（没有 CA 私钥可用）：kubelet.conf 的旧证书必须被判未完成。
	newCA, err := pki.NewCA("kubernetes-ca", pki.RSA2048, constants.DefaultCATTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Paths.CertPath(constants.CACertName), pki.EncodeCertPEM(newCA.Cert), 0o644); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("kubelet.conf cert from the old CA must not be considered complete: done=%v err=%v", done, err)
	}
}

// TestCheckDetectsCAReplacementAndReissuesClientCerts 固定 C：
// CA 文件被替换后 Check 必须为 false，Run 必须用新 CA 重新签发 kubeconfig
// 客户端证书（certs phase 不管理 KubeconfigLeaves，不能指望它）。
func TestCheckDetectsCAReplacementAndReissuesClientCerts(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	adminCertPath := c.Paths.CertPath(constants.AdminClientCertName)
	oldCert, err := os.ReadFile(adminCertPath)
	if err != nil {
		t.Fatal(err)
	}
	// 用一套全新的 CA 替换 certs 写出的 CA 文件。
	prepareCA(t, c)
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("CA 被替换后 Check 必须为 false: done=%v err=%v", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("repair Run after CA replacement: %v", err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("重新签发后 Check 必须为 true: done=%v err=%v", done, err)
	}
	newCA, err := pki.LoadCertificate(c.Paths.CertPath(constants.CACertName))
	if err != nil {
		t.Fatal(err)
	}
	newCert := readCert(t, adminCertPath)
	if newCert.CheckSignatureFrom(newCA) != nil {
		t.Fatal("admin 客户端证书必须由新 CA 重新签发")
	}
	newCertPEM, err := os.ReadFile(adminCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(newCertPEM) == string(oldCert) {
		t.Fatal("CA 替换后 admin 客户端证书必须真的重新签发")
	}
}

// TestCheckDetectsGroupChangeAndReissues 固定 C：证书 CN 不变但 O 组变化的
// kubeconfig 叶子证书必须判未完成并由 Run 重签。
func TestCheckDetectsGroupChangeAndReissues(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	ca, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatal(err)
	}
	adminCert, adminKey := c.Paths.CertPath(constants.AdminClientCertName), c.Paths.CertPath(constants.AdminClientKeyName)
	bad, err := ca.Issue(pki.CertConfig{
		CommonName:    constants.UserAdmin,
		Organizations: []string{constants.GroupSystemMasters},
		Usages:        pki.UsageClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pki.WriteCertAndKey(adminCert, adminKey, bad.Cert, bad.Key); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("O 组变化后 Check 必须为 false: done=%v err=%v", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("repair Run after group change: %v", err)
	}
	assertSubject(t, adminCert, constants.UserAdmin, []string{constants.GroupClusterAdmins})
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("组恢复后 Check 必须为 true: done=%v err=%v", done, err)
	}
}

// TestCheckDetectsClientKeyMismatchAndReissues 固定 C 的证书/私钥配对判定：
// 证书身份正确但与私钥不配对时必须判未完成并由 Run 重新成对签发。
func TestCheckDetectsClientKeyMismatchAndReissues(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	adminCert, adminKey := c.Paths.CertPath(constants.AdminClientCertName), c.Paths.CertPath(constants.AdminClientKeyName)
	otherKey, err := os.ReadFile(c.Paths.CertPath(constants.ControllerManagerClientKeyName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adminKey, otherKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || done {
		t.Fatalf("证书/私钥不配对时 Check 必须为 false: done=%v err=%v", done, err)
	}
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("repair Run after key mismatch: %v", err)
	}
	if !pki.CertificatePairMatches(adminCert, adminKey) {
		t.Fatal("Run 必须把 admin 证书/私钥重新签成一对")
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("配对修复后 Check 必须为 true: done=%v err=%v", done, err)
	}
}

// TestCheckDoesNotTreatRenewalWindowAsIncomplete 固定与 certrenew 的分工：
// 进入 30 天续期窗口的 kubeconfig 叶子证书由 certrenew 重签（并登记组件
// 重启），kubeconfig phase 的 Check/Run 不因到期窗口重签，避免绕开它的重启
// 标记。身份/签发者/配对仍然必须正确。
func TestCheckDoesNotTreatRenewalWindowAsIncomplete(t *testing.T) {
	cluster := testCluster()
	c := testContext(t, cluster, "m1")
	prepareCA(t, c)
	ctx := context.Background()
	if err := (&Phase{}).Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	ca, err := pki.LoadCA(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		t.Fatal(err)
	}
	adminCert, adminKey := c.Paths.CertPath(constants.AdminClientCertName), c.Paths.CertPath(constants.AdminClientKeyName)
	short, err := ca.Issue(pki.CertConfig{
		CommonName:    constants.UserAdmin,
		Organizations: []string{constants.GroupClusterAdmins},
		Usages:        pki.UsageClient,
		Validity:      24 * time.Hour, // 在默认 30 天续期窗口内
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pki.WriteCertAndKey(adminCert, adminKey, short.Cert, short.Key); err != nil {
		t.Fatal(err)
	}
	if done, err := (&Phase{}).Check(ctx, c); err != nil || !done {
		t.Fatalf("identity/issuer 正确、仅进入续期窗口的证书应由 certrenew 处理，Check 应为 true: done=%v err=%v", done, err)
	}
}
