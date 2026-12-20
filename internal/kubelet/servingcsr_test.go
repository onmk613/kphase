package kubelet

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
)

// makeServingCSRPEM 生成一份真实可验签的 kubelet serving CSR（PEM）。
func makeServingCSRPEM(t *testing.T, cn string, orgs []string, dns []string, ips []string) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var ipAddrs []net.IP
	for _, ip := range ips {
		ipAddrs = append(ipAddrs, net.ParseIP(ip))
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:     pkix.Name{CommonName: cn, Organization: orgs},
		DNSNames:    dns,
		IPAddresses: ipAddrs,
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func csrObject(name, requester string, request []byte) *certificatesv1.CertificateSigningRequest {
	return &certificatesv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: certificatesv1.CertificateSigningRequestSpec{
			SignerName: bootstrap.SignerKubeletServing,
			Username:   requester,
			Request:    request,
		},
	}
}

func nodeWithAddresses(name, podCIDR string, ips ...string) *corev1.Node {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{PodCIDR: podCIDR}}
	for _, ip := range ips {
		node.Status.Addresses = append(node.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: ip})
	}
	return node
}

func csrApproved(t *testing.T, client *fake.Clientset, name string) bool {
	t.Helper()
	csr, err := client.CertificatesV1().CertificateSigningRequests().Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return bootstrap.IsDecided(csr) && csr.Status.Conditions[0].Type == certificatesv1.CertificateApproved
}

// TestApproveServingCSRsValidatesAgainstNodeObject 覆盖审批的全部校验：
// 只有请求者、CN/O、DNS/IP SAN 都与 Node 对象一致的 CSR 才被批准。
func TestApproveServingCSRsValidatesAgainstNodeObject(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(
		nodeWithAddresses("w1", "10.244.1.0/24", "10.0.0.11"),
		nodeWithAddresses("w2", "10.244.2.0/24", "10.0.0.22"),
	)
	valid := csrObject("csr-valid", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1"}, []string{"10.0.0.11"}))
	podIP := csrObject("csr-podip", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1", "localhost"}, []string{"10.244.1.7"}))
	badDNS := csrObject("csr-bad-dns", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w2"}, nil))
	badIP := csrObject("csr-bad-ip", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1"}, []string{"10.0.0.99"}))
	badCN := csrObject("csr-bad-cn", "system:node:w1", makeServingCSRPEM(t, "system:node:w2", []string{"system:nodes"}, []string{"w1"}, nil))
	badOrg := csrObject("csr-bad-org", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:masters"}, []string{"w1"}, nil))
	foreign := csrObject("csr-foreign", "system:node:w2", makeServingCSRPEM(t, "system:node:w2", []string{"system:nodes"}, []string{"w2"}, []string{"10.0.0.22"}))
	unregistered := csrObject("csr-unregistered", "system:node:w9", makeServingCSRPEM(t, "system:node:w9", []string{"system:nodes"}, []string{"w9"}, []string{"10.0.0.99"}))
	decided := csrObject("csr-decided", "system:node:w1", makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1"}, []string{"10.0.0.11"}))
	decided.Status.Conditions = []certificatesv1.CertificateSigningRequestCondition{{Type: certificatesv1.CertificateDenied, Status: corev1.ConditionTrue}}
	for _, o := range []*certificatesv1.CertificateSigningRequest{valid, podIP, badDNS, badIP, badCN, badOrg, foreign, unregistered, decided} {
		if _, err := client.CertificatesV1().CertificateSigningRequests().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	// 只看 w1：自己的合法 CSR 被批准，伪造/越界的被拒绝，w2 的不碰。
	nc := NewNodeClient(client, "")
	nc.Node = "w1"
	approved, rejected, err := nc.ApproveServingCSRs(ctx)
	if err != nil {
		t.Fatalf("ApproveServingCSRs: %v", err)
	}
	if approved != 2 {
		t.Fatalf("approved = %d, want 2（valid + podIP）", approved)
	}
	if len(rejected) != 4 {
		t.Fatalf("rejected = %v, want 4 条（bad-dns/bad-ip/bad-cn/bad-org）", rejected)
	}
	joined := strings.Join(rejected, "\n")
	for _, want := range []string{"csr-bad-dns", "DNS SAN \"w2\"", "csr-bad-ip", "10.0.0.99", "csr-bad-cn", "CN", "csr-bad-org", "system:masters"} {
		if !strings.Contains(joined, want) {
			t.Errorf("拒绝原因应包含 %q：\n%s", want, joined)
		}
	}
	for _, name := range []string{"csr-valid", "csr-podip"} {
		if !csrApproved(t, client, name) {
			t.Errorf("%s 应被批准", name)
		}
	}
	for _, name := range []string{"csr-bad-dns", "csr-bad-ip", "csr-bad-cn", "csr-bad-org", "csr-foreign", "csr-unregistered", "csr-decided"} {
		if csrApproved(t, client, name) {
			t.Errorf("%s 不应被批准", name)
		}
	}

	// master（Node 为空）：审批全集群积压，含 w2 的合法 CSR 与未注册节点的 CSR。
	all := NewNodeClient(client, "")
	approved, rejected, err = all.ApproveServingCSRs(ctx)
	if err != nil {
		t.Fatalf("ApproveServingCSRs(all): %v", err)
	}
	if approved != 1 {
		t.Fatalf("approved = %d, want 1（w2 的合法 CSR）", approved)
	}
	if len(rejected) != 5 {
		t.Fatalf("rejected = %v, want 5 条", rejected)
	}
	if !csrApproved(t, client, "csr-foreign") {
		t.Error("master 应能批准其它节点的合法 CSR")
	}
	if !strings.Contains(strings.Join(rejected, "\n"), "not registered yet") {
		t.Errorf("未注册节点的 CSR 应说明原因：%v", rejected)
	}
	// 已批准的再跑一次是 no-op。
	if approved, _, err := all.ApproveServingCSRs(ctx); err != nil || approved != 0 {
		t.Fatalf("重复审批应为 no-op：approved=%d err=%v", approved, err)
	}
}

// TestApproveServingCSRsRejectsServiceDNSAndUnregisteredNodes 覆盖 bootstrap
// token -> nodeclient CSR -> serving CSR 的权限放大路径：无 IP SAN 也必须查
// Node；节点名/域名不在允许集合、Service DNS 名和 Service IP 一律拒绝。
func TestApproveServingCSRsRejectsServiceDNSAndUnregisteredNodes(t *testing.T) {
	ctx := context.Background()
	serviceNamedNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes.default.svc"}}
	reportedServiceIP := nodeWithAddresses("w1", "10.244.1.0/24", "10.0.0.11", "10.96.0.10")
	hostnameNode := nodeWithAddresses("w2", "10.244.2.0/24", "10.0.0.22")
	hostnameNode.Status.Addresses = append(hostnameNode.Status.Addresses,
		corev1.NodeAddress{Type: corev1.NodeHostName, Address: "w2.example.com"})
	client := fake.NewSimpleClientset(reportedServiceIP, hostnameNode, serviceNamedNode)

	cases := []struct {
		name   string
		csr    *certificatesv1.CertificateSigningRequest
		reason string
	}{
		{
			name: "dns-only-unregistered",
			csr: csrObject("csr-ghost", "system:node:ghost",
				makeServingCSRPEM(t, "system:node:ghost", []string{"system:nodes"}, []string{"ghost"}, nil)),
			reason: "not registered yet",
		},
		{
			name: "service-name-not-node-suffix",
			csr: csrObject("csr-svc-dns", "system:node:w1",
				makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"kubernetes.default.svc"}, nil)),
			reason: "Service",
		},
		{
			name: "service-like-node-name",
			csr: csrObject("csr-svc-node", "system:node:kubernetes.default.svc",
				makeServingCSRPEM(t, "system:node:kubernetes.default.svc", []string{"system:nodes"}, []string{"kubernetes.default.svc"}, nil)),
			reason: "Service",
		},
		{
			name: "arbitrary-node-subdomain",
			csr: csrObject("csr-node-subdomain", "system:node:w1",
				makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1.evil.example"}, nil)),
			reason: "DNS SAN",
		},
		{
			name: "service-ip-even-if-node-reports-it",
			csr: csrObject("csr-svc-ip", "system:node:w1",
				makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"w1"}, []string{"10.96.0.10"})),
			reason: "Service CIDR",
		},
		{
			name: "wildcard",
			csr: csrObject("csr-wildcard", "system:node:w1",
				makeServingCSRPEM(t, "system:node:w1", []string{"system:nodes"}, []string{"*.default.svc"}, nil)),
			reason: "wildcard",
		},
	}
	for _, tc := range cases {
		if _, err := client.CertificatesV1().CertificateSigningRequests().Create(ctx, tc.csr, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	nc := NewNodeClient(client, "")
	nc.ServiceCIDR = "10.96.0.0/12"
	approved, rejected, err := nc.ApproveServingCSRs(ctx)
	if err != nil {
		t.Fatalf("ApproveServingCSRs: %v", err)
	}
	if approved != 0 {
		t.Fatalf("approved = %d, want 0；服务名、wildcard、未注册 Node、Service IP 都必须拒绝：%v", approved, rejected)
	}
	joined := strings.Join(rejected, "\n")
	for _, want := range []string{"csr-ghost", "not registered yet", "csr-svc-dns", "Service", "csr-svc-node", "csr-node-subdomain", "csr-svc-ip", "Service CIDR", "csr-wildcard", "wildcard"} {
		if !strings.Contains(joined, want) {
			t.Errorf("拒绝原因应包含 %q：\n%s", want, joined)
		}
	}

	// Node 上报的 Hostname/DNS 地址仍必须可以正常签 serving 证书。
	good := csrObject("csr-hostname", "system:node:w2",
		makeServingCSRPEM(t, "system:node:w2", []string{"system:nodes"}, []string{"w2.example.com"}, nil))
	if _, err := client.CertificatesV1().CertificateSigningRequests().Create(ctx, good, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	all := NewNodeClient(client, "")
	all.ServiceCIDR = "10.96.0.0/12"
	approved, _, err = all.ApproveServingCSRs(ctx)
	if err != nil {
		t.Fatalf("ApproveServingCSRs(all): %v", err)
	}
	if approved != 1 || !csrApproved(t, client, "csr-hostname") {
		t.Fatalf("Node 上报的 hostname 应被批准：approved=%d", approved)
	}
}

func TestServingTLSHelpers(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	if on, err := ServerTLSBootstrapEnabled(paths); err == nil && on {
		t.Fatal("kubelet 配置缺失时不应报告已启用")
	}
	if err := os.MkdirAll(paths.Kubelet(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.KubeletConfig(), []byte("apiVersion: kubelet.config.k8s.io/v1beta1\nkind: KubeletConfiguration\nserverTLSBootstrap: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if on, err := ServerTLSBootstrapEnabled(paths); err != nil || !on {
		t.Fatalf("ServerTLSBootstrapEnabled = %v, %v, want true", on, err)
	}
	if ServingCertIssuedByCA(paths) {
		t.Fatal("没有 serving 证书时不应报告已签发")
	}
}

// TestServingCertIssuedByCAUsesKubeletServerCurrent 锁定 kubelet 的真实落盘布局：
// serverTLSBootstrap=true 时 kubelet 写 <cert-dir>/kubelet-server-current.pem
// （client-go FileStore 的 "kubelet-server" current 链接），不是 kubelet.crt
// ——后者只在关闭 bootstrap、使用自签证书时才会出现。
func TestServingCertIssuedByCAUsesKubeletServerCurrent(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	writeServingCertFixture(t, paths)
	if got := ServingCertPath(paths); !strings.HasSuffix(got, "/pki/kubelet-server-current.pem") {
		t.Fatalf("ServingCertPath = %q, want .../pki/kubelet-server-current.pem", got)
	}
	if !ServingCertIssuedByCA(paths) {
		t.Fatalf("%s 已由集群 CA 签发，ServingCertIssuedByCA 必须为 true", ServingCertPath(paths))
	}
}

// writeServingCertFixture 写入集群 CA 与一份由它签发的 serving 证书（cert+key 同文件），
// 模拟 kubelet 在 CSR 被批准后由 FileStore 落盘的产物。
func writeServingCertFixture(t *testing.T, paths constants.Paths) {
	t.Helper()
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
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "system:node:n1", Organization: []string{"system:nodes"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"n1"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.MkdirAll(filepath.Dir(paths.CertPath(constants.CACertName)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.CertPath(constants.CACertName), caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ServingCertPath(paths)), 0o755); err != nil {
		t.Fatal(err)
	}
	// kubelet 的 FileStore 把证书与私钥写在同一个 PEM 文件里。
	if err := os.WriteFile(ServingCertPath(paths), append(leafPEM, keyPEM...), 0o600); err != nil {
		t.Fatal(err)
	}
}
