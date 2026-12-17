package kubelet

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/profile"
	"github.com/onmk613/kphase/internal/render"
)

// testReporter 记录每条消息，便于测试断言面向运维人员的输出。
type testReporter struct {
	mu  sync.Mutex
	msg []string
}

func (r *testReporter) log(level, format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msg = append(r.msg, level+": "+fmt.Sprintf(format, args...))
}

func (r *testReporter) Debugf(format string, args ...any) { r.log("debug", format, args...) }
func (r *testReporter) Infof(format string, args ...any)  { r.log("info", format, args...) }
func (r *testReporter) Warnf(format string, args ...any)  { r.log("warn", format, args...) }
func (r *testReporter) Errorf(format string, args ...any) { r.log("error", format, args...) }
func (r *testReporter) Step(name string) func(error) {
	r.log("step", "%s", name)
	return func(error) {}
}
func (r *testReporter) Result(ok bool, format string, args ...any) {
	r.log("result", "%v "+format, append([]any{ok}, args...)...)
}

func (r *testReporter) warnCount(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.msg {
		if strings.HasPrefix(m, "warn:") && strings.Contains(m, sub) {
			n++
		}
	}
	return n
}

type fakeClock struct {
	now    time.Time
	sleeps int
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1700000000, 0).UTC()} }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(d time.Duration) {
	c.sleeps++
	c.now = c.now.Add(d)
}

type okHealth struct{}

func (okHealth) Check(context.Context, controlplane.HealthCheck) error { return nil }

type failHealth struct{ err error }

func (f failHealth) Check(context.Context, controlplane.HealthCheck) error { return f.err }

// harness 把 phase 接到以临时目录为根的文件系统与内存替身上。
type harness struct {
	phase  *Phase
	pc     *phase.Context
	spec   *render.Spec
	svc    *MemoryServiceManager
	node   *FakeNodeClient
	inst   *kubeletpkg.BinaryInstaller
	clock  *fakeClock
	report *testReporter
	host   *clusterconfig.Host
	// servingPEM 是 CA 签发的 kubelet serving 证书（issueServingCert 生成）。
	servingPEM []byte
}

func clusterForTest(mode string) *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(c)
	return c
}

func newHarness(t *testing.T, mode, node string, withArtifact bool) *harness {
	t.Helper()
	cluster := clusterForTest(mode)
	host, ok := cluster.Cluster.Hosts.FindHost(node)
	if !ok {
		t.Fatalf("节点 %s 不在配置里", node)
	}
	paths := constants.Paths{Root: t.TempDir()}
	report := &testReporter{}
	b := bom.MustLoad()
	pc := &phase.Context{
		Cluster: cluster,
		Host:    host,
		BOM:     b,
		Paths:   paths,
		Release: b.Release,
		Report:  report,
		Now:     func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
	spec, err := phase.DesiredSpec(pc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if withArtifact {
		src := filepath.Join(paths.ArtifactDir(b.Release), "bin", "k8s", "kubelet")
		if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte("kubelet-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inst := &kubeletpkg.BinaryInstaller{Paths: paths, Release: b.Release, BOM: b}
	svc := NewMemoryServiceManager()
	nc := &FakeNodeClient{Ready: map[string]bool{node: true}}
	clock := newFakeClock()
	p := &Phase{
		ServiceManager: svc,
		NodeClient:     nc,
		Installer:      inst,
		WaitKnobs: phase.WaitKnobs{
			Sleep:    clock.Sleep,
			Clock:    clock.Now,
			Timeout:  6 * time.Second,
			Interval: 2 * time.Second,
		},
		Health: okHealth{},
	}
	h := &harness{phase: p, pc: pc, spec: spec, svc: svc, node: nc, inst: inst, clock: clock, report: report, host: host}
	// 默认把 serving 证书置为“已由集群 CA 签发”：大多数测试只关心文件/服务/注册；
	// serving CSR 流程的测试会删掉它。
	h.issueServingCert(t)
	return h
}

// issueServingCert 在测试根下写入集群 CA 与一份由它签发的 kubelet serving 证书，
// 模拟“serving CSR 已批准、kubelet 已拿到 CA 签发的证书”。证书内容保存在
// h.servingPEM，供测试在“审批后落盘”时重放。
func (h *harness) issueServingCert(t *testing.T) {
	t.Helper()
	if h.servingPEM != nil {
		if err := os.WriteFile(h.pc.Paths.Kubelet()+"/pki/kubelet-server-current.pem", h.servingPEM, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "system:node:" + h.host.Name, Organization: []string{"system:nodes"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{h.host.Name},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	h.servingPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	for path, data := range map[string][]byte{
		h.pc.Paths.CertPath(constants.CACertName):                caPEM,
		h.pc.Paths.Kubelet() + "/pki/kubelet-server-current.pem": h.servingPEM,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// writeBootstrapOutput 模拟 kubelet 已完成 TLS Bootstrap。
func (h *harness) writeBootstrapOutput(t *testing.T) {
	t.Helper()
	p := h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if err := os.MkdirAll(h.pc.Paths.Kubernetes(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPhaseIsRegistered(t *testing.T) {
	p, ok := phase.Default().Get(PhaseName)
	if !ok {
		t.Fatal("kubelet phase 必须通过 init() 注册")
	}
	if p.Applies(&phase.Context{}) {
		t.Fatal("没有 Host 时 kubelet phase 不应适用")
	}
	if !p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "w1", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}}) {
		t.Fatal("worker 必须运行 kubelet")
	}
}

func TestRunWritesFilesAndCheckBecomesDone(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	ctx := context.Background()

	done, err := h.phase.Check(ctx, h.pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("全新节点不能报告完成")
	}

	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// kubelet 配置必须落盘，内容与渲染结果一致。
	cfg, err := os.ReadFile(h.pc.Paths.KubeletConfig())
	if err != nil {
		t.Fatalf("kubelet 配置未写入: %v", err)
	}
	wantCfg, _ := h.spec.Find(h.pc.Paths.KubeletConfig())
	if string(cfg) != string(wantCfg.Content) {
		t.Fatal("kubelet 配置内容与渲染结果不一致")
	}
	// binary 模式的 unit 必须来自渲染结果。
	unitPath := kubeletpkg.UnitPath(h.pc.Paths)
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("kubelet.service 未写入: %v", err)
	}
	wantUnit, ok := kubeletpkg.UnitFile(h.spec, h.pc.Paths)
	if !ok {
		t.Fatal("binary 模式必须渲染 kubelet.service")
	}
	if string(unit) != string(wantUnit) {
		t.Fatalf("落盘的 unit 与渲染结果不一致:\n%s", unit)
	}
	// render 对每个 token 做双引号 + systemd 转义，ExecStart 的二进制是带引号的 token。
	if !strings.Contains(string(unit), `ExecStart="/usr/local/bin/kubelet"`) {
		t.Fatalf("unit 的 ExecStart 必须用 /usr/local/bin 稳定路径:\n%s", unit)
	}
	if !h.svc.Enabled[kubeletpkg.UnitName] || !h.svc.Active[kubeletpkg.UnitName] {
		t.Fatalf("kubelet.service 必须被启用并启动: %+v", h.svc.Calls)
	}
	// 首次安装没有旧文件可备份，因此备份目录应为空（备份只针对被替换的内容）。
	if got := countFiles(t, h.pc.Paths.Backup()); got != 0 {
		t.Fatalf("首次安装不应产生备份，实际 %d 个文件", got)
	}

	done, err = h.phase.Check(ctx, h.pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Fatal("安装完成后 Check 必须为真")
	}

	// 幂等：再跑一次不产生任何文件变更。
	before, _ := os.Stat(h.pc.Paths.KubeletConfig())
	backupsBefore := countFiles(t, h.pc.Paths.Backup())
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("第二次 Run: %v", err)
	}
	after, _ := os.Stat(h.pc.Paths.KubeletConfig())
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("幂等运行不应重写 kubelet 配置")
	}
	if got := countFiles(t, h.pc.Paths.Backup()); got != backupsBefore {
		t.Fatalf("幂等运行产生了新的备份：%d -> %d", backupsBefore, got)
	}
}

func TestMasterWaitsOnlyForLocalHealth(t *testing.T) {
	// master 的 kubelet 只等本机 healthz（注册由 mark-control-plane 确认），
	// Run 不查询 Node Ready。
	h := newHarness(t, "staticpod", "m1", true)
	h.node.Ready["m1"] = false
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("master 不应等待 Node Ready: %v", err)
	}
	if h.node.NodeReadyCalls != 0 {
		t.Fatalf("master 的 Run 不应查询 Node（调用了 %d 次）", h.node.NodeReadyCalls)
	}
}

// TestDescribeDryRunIsReadOnly：dry-run 预览只读——不写文件、不动服务、不等待。
func TestDescribeDryRunIsReadOnly(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)

	lines, err := h.phase.DescribeDryRun(context.Background(), h.pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"kubelet 二进制", kubeletpkg.UnitName, "重启", "serving CSR"} {
		if !strings.Contains(joined, want) {
			t.Errorf("预览应包含 %q：%v", want, lines)
		}
	}
	if _, err := os.Stat(h.pc.Paths.KubeletConfig()); err == nil {
		t.Fatal("dry-run 预览不应写 kubelet 配置")
	}
	if len(h.svc.Calls) != 0 {
		t.Fatalf("dry-run 预览不应调用服务管理: %v", h.svc.Calls)
	}
	if h.node.NodeReadyCalls != 0 {
		t.Fatal("dry-run 预览不应等待节点就绪")
	}
}

func TestMasterDoesNotNeedBootstrapFile(t *testing.T) {
	h := newHarness(t, "binary", "m1", true)
	// 故意不创建 kubelet.conf：master 的 kubelet.conf 由 kubeconfig 阶段直签。
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("master 不应等待 bootstrap: %v", err)
	}
}

func TestWorkerWaitsForBootstrapBeforeNodeReady(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	err := h.phase.Run(context.Background(), h.pc)
	if err == nil {
		t.Fatal("worker 在 kubelet.conf 出现前不应成功")
	}
	if !strings.Contains(err.Error(), constants.KubeletKubeconfigName) {
		t.Fatalf("错误应说明在等 kubelet.conf: %v", err)
	}
	if h.node.NodeReadyCalls != 0 {
		t.Fatalf("kubelet.conf 未出现时不应查询 Node（调用了 %d 次）", h.node.NodeReadyCalls)
	}
	// 引导完成后同一次 install 重跑即可通过。
	h.writeBootstrapOutput(t)
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("引导完成后 Run 应成功: %v", err)
	}
}

func TestNodeNeverReadyTimesOutWithNodeAndHealthEndpoint(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	h.node.Ready["w1"] = false
	h.phase.Health = failHealth{err: errors.New("connection refused")}

	err := h.phase.Run(context.Background(), h.pc)
	if err == nil {
		t.Fatal("节点不 Ready 必须超时报错")
	}
	msg := err.Error()
	for _, want := range []string{"w1", "http://127.0.0.1:10248/healthz", "connection refused", "kubectl get csr"} {
		if !strings.Contains(msg, want) {
			t.Errorf("超时错误 %q 缺少 %q", msg, want)
		}
	}
	if h.clock.sleeps == 0 {
		t.Fatal("超时前必须轮询等待")
	}
}

func TestMasterLocalHealthTimesOut(t *testing.T) {
	h := newHarness(t, "binary", "m1", true)
	h.phase.Health = failHealth{err: errors.New("connection refused")}
	err := h.phase.Run(context.Background(), h.pc)
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("本机 kubelet 不健康时 master 必须超时报错: %v", err)
	}
}

func TestServiceRestartFailureRollsBackFiles(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)

	// 上一次安装留下的配置内容与新渲染结果不同。
	if err := os.MkdirAll(filepath.Dir(h.pc.Paths.KubeletConfig()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.pc.Paths.KubeletConfig(), []byte("previous-config"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.svc.RestartErr[kubeletpkg.UnitName] = errors.New("unit failed to start")

	err := h.phase.Run(context.Background(), h.pc)
	if err == nil {
		t.Fatal("服务启动失败必须让 Run 失败")
	}
	if !strings.Contains(err.Error(), "已回滚") {
		t.Fatalf("错误应说明已回滚: %v", err)
	}
	got, readErr := os.ReadFile(h.pc.Paths.KubeletConfig())
	if readErr != nil {
		t.Fatalf("旧配置应被恢复: %v", readErr)
	}
	if string(got) != "previous-config" {
		t.Fatalf("配置未回滚: %q", got)
	}
	if _, statErr := os.Stat(kubeletpkg.UnitPath(h.pc.Paths)); statErr == nil {
		t.Fatal("新写入的 unit 应在回滚时删除")
	}
	// 被替换的文件必须先备份到 /usr/local/kphase/backup/<ts>/。
	backups := listFiles(t, h.pc.Paths.Backup())
	if len(backups) != 1 || filepath.Base(backups[0]) != filepath.Base(h.pc.Paths.KubeletConfig()) {
		t.Fatalf("备份文件不对: %v", backups)
	}
	if data, _ := os.ReadFile(backups[0]); string(data) != "previous-config" {
		t.Fatalf("备份内容 = %q", data)
	}
}

func TestInstallFailureStopsBeforeWritingFiles(t *testing.T) {
	h := newHarness(t, "binary", "w1", false) // 没有导入物料 / no artifact imported
	h.writeBootstrapOutput(t)
	err := h.phase.Run(context.Background(), h.pc)
	if err == nil {
		t.Fatal("物料缺失必须报错")
	}
	if !strings.Contains(err.Error(), "bundle load") {
		t.Fatalf("错误应告诉操作员导入物料: %v", err)
	}
	if _, statErr := os.Stat(h.pc.Paths.KubeletConfig()); statErr == nil {
		t.Fatal("二进制安装失败时不应写任何文件")
	}
}

func TestCheckDetectsBinaryDrift(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	ctx := context.Background()
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err := h.phase.Check(ctx, h.pc)
	if err != nil || !done {
		t.Fatalf("Check = %v, %v", done, err)
	}
	dir := h.inst.InstallDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kubelet"), []byte("drift"), 0o755); err != nil {
		t.Fatal(err)
	}
	done, err = h.phase.Check(ctx, h.pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("二进制漂移时 Check 必须为假")
	}
}

func TestCheckDetectsMissingNodeClient(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	ctx := context.Background()
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 模拟 worker 的 kubeconfig 不可用：Check 应按“未完成”处理而不是报错。
	h.phase.NodeClient = nil
	if err := os.Remove(h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)); err != nil {
		t.Fatal(err)
	}
	done, err := h.phase.Check(ctx, h.pc)
	if err != nil {
		t.Fatalf("Check 不应因为缺少客户端而失败: %v", err)
	}
	if done {
		t.Fatal("无法确认 Node Ready 时不能报告完成")
	}
}

// TestRunApprovesPendingServingCSRs：master 上 Run 审批积压的 serving CSR，并在
// 本机 serving 证书由集群 CA 签发后结束；审批不通过的 CSR 以原因告警。
func TestRunApprovesPendingServingCSRs(t *testing.T) {
	h := newHarness(t, "binary", "m1", true)
	// 本机 serving 证书还是自签的：CSR 批准后 kubelet 才会拿到 CA 签发的证书。
	servingCert := h.pc.Paths.Kubelet() + "/pki/kubelet-server-current.pem"
	if err := os.Remove(servingCert); err != nil {
		t.Fatal(err)
	}
	h.node.Pending = 2
	h.node.ApproveResult = ApproveResult{
		Approved: 1,
		Rejected: []string{"csr-odd（system:node:w9）：DNS SAN \"evil\" 不属于节点 w9"},
	}
	h.node.OnApprove = func() {
		// 模拟 kube-controller-manager 签发 + kubelet 落盘。
		if err := os.WriteFile(servingCert, h.servingPEM, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.node.ApproveCalls == 0 {
		t.Fatal("master 上必须尝试审批 serving CSR")
	}
	if n := h.report.warnCount("未通过校验"); n == 0 {
		t.Fatalf("未通过校验的 CSR 必须以原因告警：%v", h.report.msg)
	}
	// 证书已按 kubelet 的真实布局落盘（kubelet-server-current.pem）：不能再告警
	// “没有由集群 CA 签发”，否则会掩盖真正的签发失败。
	if n := h.report.warnCount("没有由集群 CA 签发"); n != 0 {
		t.Fatalf("证书已签发时不应告警未签发：%v", h.report.msg)
	}
}

// TestRunWarnsWhenServingCSRStaysPending：worker 上证书未签发时 Run 必须告警并
// 指向 master；审批是 master 的外部动作，worker 本地配置完成后 Check 视为收敛。
func TestRunWarnsWhenServingCSRStaysPending(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	if err := os.Remove(h.pc.Paths.Kubelet() + "/pki/kubelet-server-current.pem"); err != nil {
		t.Fatal(err)
	}
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := h.report.warnCount("master 审批"); n == 0 {
		t.Fatalf("serving 证书未签发时必须告警并指向 master：%v", h.report.msg)
	}
	done, err := h.phase.Check(context.Background(), h.pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Fatal("worker 本地配置已完成，Check 应为 true（审批是 master 的外部动作）")
	}
}

// TestWorkerWithoutApprovalPermissionOnlyWarns：worker 只有 kubelet.conf 身份，
// 统计/审批 CSR 会被拒绝；Run 不能因此失败，也不能进入等待，而是告警指向 master。
func TestWorkerWithoutApprovalPermissionOnlyWarns(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	if err := os.Remove(h.pc.Paths.Kubelet() + "/pki/kubelet-server-current.pem"); err != nil {
		t.Fatal(err)
	}
	before := h.clock.sleeps
	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := h.report.warnCount("master 审批"); n == 0 {
		t.Fatalf("worker 无审批权限时必须告警并指向 master：%v", h.report.msg)
	}
	if h.node.ApproveCalls != 0 {
		t.Fatal("没有权限时不应进入审批循环")
	}
	if h.clock.sleeps != before {
		t.Fatalf("没有权限时不应等待：%d -> %d", before, h.clock.sleeps)
	}
}

// TestKubeletFlagsUseBootstrapForWorkersAndDirectForMasters 断言不会把两种
// kubeconfig 用混：worker 用引导令牌换证书，master 用直签凭据。
func TestKubeletFlagsUseBootstrapForWorkersAndDirectForMasters(t *testing.T) {
	prof, err := profile.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		node      string
		master    bool
		wantBoot  bool
		bootstrap string
		kubeconf  string
	}{
		{node: "m1", master: true},
		{node: "w1", master: false, wantBoot: true},
	} {
		t.Run(tc.node, func(t *testing.T) {
			cluster := clusterForTest("binary")
			host, _ := cluster.Cluster.Hosts.FindHost(tc.node)
			paths := constants.Paths{Root: t.TempDir()}
			rc := &render.Context{Cluster: cluster, Host: host, BOM: bom.MustLoad(), Paths: paths, Release: bom.MustLoad().Release}
			data, err := render.KubeletFlags(rc)
			if err != nil {
				t.Fatalf("KubeletFlags: %v", err)
			}
			bootstrapConf := paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
			kubeletConf := paths.KubeconfigPath(constants.KubeletKubeconfigName)

			if tc.master {
				if data.BootstrapKubeconfigFile != "" {
					t.Fatalf("master 不应引用引导 kubeconfig，实际 %q", data.BootstrapKubeconfigFile)
				}
			} else if data.BootstrapKubeconfigFile != bootstrapConf {
				t.Fatalf("worker 的引导 kubeconfig = %q, want %q", data.BootstrapKubeconfigFile, bootstrapConf)
			}
			if data.KubeletKubeconfigFile != kubeletConf {
				t.Fatalf("kubelet kubeconfig = %q, want %q", data.KubeletKubeconfigFile, kubeletConf)
			}

			flags, err := prof.RenderFlags(constants.ComponentKubelet, data)
			if err != nil {
				t.Fatalf("RenderFlags: %v", err)
			}
			joined := strings.Join(flags, " ")
			if !strings.Contains(joined, "--kubeconfig="+kubeletConf) {
				t.Errorf("缺少 --kubeconfig=%s: %s", kubeletConf, joined)
			}
			if tc.wantBoot {
				if !strings.Contains(joined, "--bootstrap-kubeconfig="+bootstrapConf) {
					t.Errorf("worker 必须用引导 kubeconfig: %s", joined)
				}
			} else if strings.Contains(joined, "--bootstrap-kubeconfig="+bootstrapConf) {
				t.Errorf("master 不应使用 worker 的引导 kubeconfig: %s", joined)
			}
			if strings.Contains(joined, constants.CAKeyName) {
				t.Errorf("kubelet 不应接触 CA 私钥: %s", joined)
			}
		})
	}
}

func TestAppliesOnlyToWorkers(t *testing.T) {
	p := &Phase{}
	if p.Applies(&phase.Context{}) {
		t.Fatal("没有 Host 时不适用")
	}
	if p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "m1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}}}) {
		t.Fatal("纯控制面 master 没有 kubelet")
	}
	for _, roles := range [][]clusterconfig.Role{{clusterconfig.RoleWorker}, {clusterconfig.RoleMaster, clusterconfig.RoleWorker}} {
		if !p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "n1", Roles: roles}}) {
			t.Fatalf("roles %v 应该运行 kubelet", roles)
		}
	}
}

// countFiles 统计 dir 下的普通文件数（目录不存在时为 0）。
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	return len(listFiles(t, dir))
}

// listFiles 返回 dir 下的所有普通文件。
func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("遍历 %s 失败: %v", dir, err)
	}
	return out
}

func TestSwitchKubeletToLocalProxy(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	path := h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`apiVersion: v1
kind: Config
clusters:
- name: kphase
  cluster: {server: "https://10.0.0.1:6443", insecure-skip-tls-verify: true}
contexts:
- name: kphase
  context: {cluster: kphase, user: kubelet}
current-context: kphase
users:
- name: kubelet
  user: {token: bootstrap}
`)
	if err := os.WriteFile(path, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	h.phase.switchKubeletToLocalProxy(h.pc)
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	want := fmt.Sprintf("https://127.0.0.1:%d", constants.APIServerPort)
	if cl == nil || cl.Server != want {
		t.Fatalf("kubelet.conf server = %v, want %s", cl, want)
	}
}

func TestNeedLocalProxySwitch(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	path := h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`apiVersion: v1
kind: Config
clusters:
- name: kphase
  cluster: {server: "https://10.0.0.1:6443", insecure-skip-tls-verify: true}
contexts:
- name: kphase
  context: {cluster: kphase, user: kubelet}
current-context: kphase
users:
- name: kubelet
  user: {token: bootstrap}
`)
	if err := os.WriteFile(path, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if !h.phase.needLocalProxySwitch(h.pc) {
		t.Fatal("直连 master 的 kubelet.conf 应需要切换")
	}
	h.phase.switchKubeletToLocalProxy(h.pc)
	if h.phase.needLocalProxySwitch(h.pc) {
		t.Fatal("切到 127.0.0.1:6443 后不应再需要切换")
	}
}

// writeKubeletKubeconfig 写入一份 TLS Bootstrap 完成后形态的 kubelet.conf，
// 用于测试 server 入口的漂移与切换。
func (h *harness) writeKubeletKubeconfig(t *testing.T, server string) string {
	t.Helper()
	path := h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: kphase
  cluster: {server: %q, insecure-skip-tls-verify: true}
contexts:
- name: kphase
  context: {cluster: kphase, user: kubelet}
current-context: kphase
users:
- name: kubelet
  user: {token: bootstrap}
`, server)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSwitchKubeletToControlPlaneEndpoint 覆盖 externalEndpoints 模式下改
// LB 的 IP/端口后，存量 worker 的 kubelet.conf 必须改指新入口。
func TestSwitchKubeletToControlPlaneEndpoint(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	h.pc.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:16443"}
	path := h.writeKubeletKubeconfig(t, "https://10.0.0.1:6443")

	if !h.phase.needControlPlaneSwitch(h.pc) {
		t.Fatal("kubelet.conf 指向旧入口时应需要切换")
	}
	if !h.phase.switchKubeletToControlPlaneEndpoint(h.pc) {
		t.Fatal("切换应报告文件发生变化")
	}
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	if cl == nil || cl.Server != "https://vip.example.com:16443" {
		t.Fatalf("kubelet.conf server = %v, want https://vip.example.com:16443", cl)
	}
	if h.phase.needControlPlaneSwitch(h.pc) {
		t.Fatal("切到当前入口后不应再需要切换")
	}
	if h.phase.switchKubeletToControlPlaneEndpoint(h.pc) {
		t.Fatal("已指向当前入口时不应再次改写")
	}
}

// TestControlPlaneSwitchOnlyForExternalWorkers 固定切换的适用范围：
// 本地代理模式（externalEndpoints 为空）和 master 都不走这条路径。
func TestControlPlaneSwitchOnlyForExternalWorkers(t *testing.T) {
	worker := newHarness(t, "staticpod", "w1", false)
	worker.writeKubeletKubeconfig(t, "https://10.0.0.1:6443")
	if worker.phase.needControlPlaneSwitch(worker.pc) {
		t.Fatal("本地代理模式下 kubelet.conf 应指向 127.0.0.1，不应走外部入口切换")
	}

	master := newHarness(t, "binary", "m1", false)
	master.pc.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:16443"}
	master.writeKubeletKubeconfig(t, "https://127.0.0.1:6443")
	if master.phase.needControlPlaneSwitch(master.pc) {
		t.Fatal("master 的 kubelet.conf 指向本机 apiserver，不适用外部入口切换")
	}
}

// TestRunSwitchesWorkerToNewExternalEndpoint 覆盖 repair 的完整路径：
// kubelet.conf 还是旧入口时，Run 必须在等待 Ready 之前改指新入口并重启
// kubelet；否则旧入口失效后 repair 会卡在等待里。
func TestRunSwitchesWorkerToNewExternalEndpoint(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.pc.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:16443"}
	path := h.writeKubeletKubeconfig(t, "https://10.0.0.1:6443")

	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	if cl == nil || cl.Server != "https://vip.example.com:16443" {
		t.Fatalf("kubelet.conf server = %v, want https://vip.example.com:16443", cl)
	}
	if !h.svc.Called("restart", kubeletpkg.UnitName) {
		t.Fatalf("切换入口后必须重启 kubelet: %v", h.svc.Calls)
	}
}

// TestSwitchKubeletEndpointPreservesKubeconfigCustomizations 固定改指入口时
// 只修改当前 context 对应 cluster 的 server：TLS/代理等 kubeconfig 字段、
// 其它 context/user 与文件权限都必须原样保留。
func TestSwitchKubeletEndpointPreservesKubeconfigCustomizations(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	h.pc.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:16443"}

	path := h.pc.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `apiVersion: v1
kind: Config
clusters:
- name: kphase
  cluster:
    server: https://10.0.0.1:6443
    tls-server-name: kubelet.k8s.internal
    proxy-url: http://proxy.example:3128
    insecure-skip-tls-verify: true
- name: other
  cluster: {server: "https://other.example:6443", insecure-skip-tls-verify: true}
contexts:
- name: kphase
  context: {cluster: kphase, user: kubelet}
- name: other
  context: {cluster: other, user: other}
current-context: kphase
users:
- name: kubelet
  user: {token: keep-me}
- name: other
  user: {token: other-token}
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	if !h.phase.switchKubeletToControlPlaneEndpoint(h.pc) {
		t.Fatal("旧入口应触发改写")
	}
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	if cl == nil || cl.Server != "https://vip.example.com:16443" {
		t.Fatalf("kubelet.conf server = %v, want https://vip.example.com:16443", cl)
	}
	if cl.TLSServerName != "kubelet.k8s.internal" {
		t.Errorf("tls-server-name 被改写：%q", cl.TLSServerName)
	}
	if cl.ProxyURL != "http://proxy.example:3128" {
		t.Errorf("proxy-url 被改写：%q", cl.ProxyURL)
	}
	if !cl.InsecureSkipTLSVerify {
		t.Error("insecure-skip-tls-verify 丢失")
	}
	if other := loaded.Clusters["other"]; other == nil || other.Server != "https://other.example:6443" {
		t.Errorf("其它 cluster 被改写：%+v", other)
	}
	if u := loaded.AuthInfos["kubelet"]; u == nil || u.Token != "keep-me" {
		t.Errorf("kubelet 凭据被改写：%+v", u)
	}
	if _, ok := loaded.AuthInfos["other"]; !ok {
		t.Error("其它 user 丢失")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("kubelet.conf 权限 = %04o, want 0600", mode)
	}
}

// TestLocalProxySwitchFollowsConfiguredPort 固定本地代理端口跟随
// controlPlane.apiServer.port。
func TestLocalProxySwitchFollowsConfiguredPort(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	h.pc.Cluster.ControlPlane.APIServer.Port = 16443
	path := h.writeKubeletKubeconfig(t, "https://10.0.0.1:16443")

	if !h.phase.needLocalProxySwitch(h.pc) {
		t.Fatal("直连 master 的 kubelet.conf 应需要切到本地代理")
	}
	if !h.phase.switchKubeletToLocalProxy(h.pc) {
		t.Fatal("切换应报告文件发生变化")
	}
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	if cl == nil || cl.Server != "https://127.0.0.1:16443" {
		t.Fatalf("kubelet.conf server = %v, want https://127.0.0.1:16443", cl)
	}
}

// TestRunSwitchesLocalProxyPortBeforeWait 固定端口变更时的 repair 路径：
// kubelet.conf 还指着旧本地代理端口时，Run 必须在等待 Ready 之前切换，
// 否则 Node 永远不 Ready，流程卡在 wait。
func TestRunSwitchesLocalProxyPortBeforeWait(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.pc.Cluster.ControlPlane.APIServer.Port = 16443
	path := h.writeKubeletKubeconfig(t, "https://127.0.0.1:6443")

	if err := h.phase.Run(context.Background(), h.pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	loaded, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cl := loaded.Clusters[loaded.Contexts[loaded.CurrentContext].Cluster]
	if cl == nil || cl.Server != "https://127.0.0.1:16443" {
		t.Fatalf("kubelet.conf server = %v, want https://127.0.0.1:16443", cl)
	}
	if !h.svc.Called("restart", kubeletpkg.UnitName) {
		t.Fatalf("切换端口后必须重启 kubelet: %v", h.svc.Calls)
	}
}

func TestWaitLocalProxyReady(t *testing.T) {
	h := newHarness(t, "staticpod", "w1", false)
	h.phase.Health = failHealth{err: errors.New("haproxy down")}
	h.phase.WaitKnobs = phase.WaitKnobs{
		Timeout: 5 * time.Millisecond, Interval: time.Millisecond,
		Sleep: func(time.Duration) {}, Clock: h.clock.Now,
	}
	if err := h.phase.waitLocalProxyReady(context.Background(), h.pc); err == nil {
		t.Fatal("本地代理未就绪时应返回错误")
	}
	h.phase.Health = okHealth{}
	if err := h.phase.waitLocalProxyReady(context.Background(), h.pc); err != nil {
		t.Fatalf("本地代理就绪后应通过: %v", err)
	}
}

// TestPatchUpgradeRestartsKubelet：release 变了（二进制换了）即使配置未变，
// Check 也为 false、Run 必须 restart kubelet；同 release 幂等重跑不重启。
func TestPatchUpgradeRestartsKubelet(t *testing.T) {
	h := newHarness(t, "binary", "w1", true)
	h.writeBootstrapOutput(t)
	ctx := context.Background()
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	if done, err := h.phase.Check(ctx, h.pc); err != nil || !done {
		t.Fatalf("首次 Run 后 Check 应为完成（done=%v err=%v）", done, err)
	}
	// 幂等重跑：不重启。
	h.svc.Calls = nil
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("幂等 Run: %v", err)
	}
	if h.svc.Called("restart", kubeletpkg.UnitName) {
		t.Fatalf("同 release 幂等重跑不应重启 kubelet: %v", h.svc.Calls)
	}
	// release 变化。
	h.pc.PreviousRelease, h.pc.Release = h.pc.Release, "v1.37.2-kp.1"
	done, err := h.phase.Check(ctx, h.pc)
	if err != nil || done {
		t.Fatalf("release 变化时 Check 必须为 false（done=%v err=%v）", done, err)
	}
	h.svc.Calls = nil
	if err := h.phase.Run(ctx, h.pc); err != nil {
		t.Fatalf("升级 Run: %v", err)
	}
	if !h.svc.Called("restart", kubeletpkg.UnitName) {
		t.Fatalf("升级后必须重启 kubelet: %v", h.svc.Calls)
	}
}
