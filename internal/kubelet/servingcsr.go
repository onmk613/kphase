package kubelet

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
)

// kubelet serving TLS 的就绪判据与 CSR 审批。
//
// kubelet-config 开启 serverTLSBootstrap 后，kubelet 启动时先以自签证书服务，
// 同时用 kubelet.conf 的身份发起 kubernetes.io/kubelet-serving CSR；apiserver 带
// --kubelet-certificate-authority，只信任集群 CA 签发的 serving 证书，所以 CSR
// 不被批准时 kubectl logs/exec/port-forward 全部失败（x509）。
// kube-controller-manager 对这个 signer 永不自动批准（只自动批准 nodeclient /
// selfnodeclient），kubeadm 也把它留给运维 `kubectl certificate approve`。
// kphase 没有常驻控制器，因此由持有 admin 凭据的节点（master 的 kubelet phase）
// 在安装/修复时审批：自己的 CSR，加上集群里其它节点积压的 CSR。

// servingCertFile 是 kubelet 在 serverTLSBootstrap 下当前生效的 serving 证书文件名。
//
// kubelet 用 client-go 的 FileStore 落盘（pairNamePrefix "kubelet-server"）：
// <cert-dir>/kubelet-server-current.pem 是指向 kubelet-server-<时间戳>.pem 的
// 符号链接，单个 PEM 文件同时包含证书与私钥。kubelet.crt 是关闭
// serverTLSBootstrap 时生成的自签证书（见 kubelet InitializeTLS），不能作为
// “已由集群 CA 签发”的判据。
const servingCertFile = "kubelet-server-current.pem"

// ServingCertPath 返回 kubelet 在 serverTLSBootstrap 下当前 serving 证书的路径。
func ServingCertPath(paths constants.Paths) string {
	return paths.Kubelet() + "/pki/" + servingCertFile
}

// ServingCertIssuedByCA 报告 kubelet 的 serving 证书是否已由集群 CA 签发。
// 证书或 CA 缺失、解析失败都返回 false：它们都意味着“还没就绪”，
// 真正的原因由审批环节给出。
func ServingCertIssuedByCA(paths constants.Paths) bool {
	leafPEM, err := os.ReadFile(ServingCertPath(paths))
	if err != nil {
		return false
	}
	caPEM, err := os.ReadFile(paths.CertPath(constants.CACertName))
	if err != nil {
		return false
	}
	leaf, err := parsePEMCertificate(leafPEM)
	if err != nil {
		return false
	}
	ca, err := parsePEMCertificate(caPEM)
	if err != nil {
		return false
	}
	return leaf.CheckSignatureFrom(ca) == nil
}

// ServerTLSBootstrapEnabled 报告本机 kubelet 配置是否开启了 serverTLSBootstrap。
// 未开启时 kubelet 永远使用自签证书，审批环节与就绪判据都应跳过。
func ServerTLSBootstrapEnabled(paths constants.Paths) (bool, error) {
	data, err := os.ReadFile(paths.KubeletConfig())
	if err != nil {
		return false, err
	}
	var cfg struct {
		ServerTLSBootstrap bool `yaml:"serverTLSBootstrap"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return false, fmt.Errorf("failed to parse %s: %w", paths.KubeletConfig(), err)
	}
	return cfg.ServerTLSBootstrap, nil
}

// parsePEMCertificate 取出第一段 PEM CERTIFICATE。
func parsePEMCertificate(pemBytes []byte) (*x509.Certificate, error) {
	for {
		block, rest := pem.Decode(pemBytes)
		if block == nil {
			return nil, fmt.Errorf("no PEM certificate found")
		}
		if block.Type == "CERTIFICATE" {
			return x509.ParseCertificate(block.Bytes)
		}
		pemBytes = rest
	}
}

// ApproveServingCSRs 实现 NodeClient：审批通过校验的 kubelet serving CSR。
//
// 范围：c.Node 非空时只看该节点的 CSR；为空时（master）审批全集群积压的 CSR。
// 每个 CSR 都要过 validateServingCSR；不通过的不会被批准，而是以
// "<csr>（<请求者>）：<原因>" 的形式放进 rejected，供 phase 告警。
// 返回值：本次新批准的数量、仍未获批准的 CSR 描述。
func (c *ClientNodeClient) ApproveServingCSRs(ctx context.Context) (approved int, rejected []string, err error) {
	if c.Client == nil {
		return 0, nil, fmt.Errorf("no Kubernetes client configured; cannot approve kubelet serving CSRs")
	}
	list, err := c.Client.CertificatesV1().CertificateSigningRequests().List(ctx, metav1.ListOptions{
		FieldSelector: "spec.signerName=" + bootstrap.SignerKubeletServing,
	})
	if err != nil {
		return 0, nil, fmt.Errorf("failed to query kubelet serving CSRs: %w", err)
	}
	for i := range list.Items {
		csr := &list.Items[i]
		if csr.Spec.SignerName != bootstrap.SignerKubeletServing || bootstrap.IsDecided(csr) {
			continue
		}
		if c.Node != "" && csr.Spec.Username != nodeUser(c.Node) {
			continue
		}
		if reason, ok := c.validateServingCSR(ctx, csr); !ok {
			rejected = append(rejected, fmt.Sprintf("%s (%s): %s", csr.Name, csr.Spec.Username, reason))
			continue
		}
		if err := approveCSR(ctx, c.Client, csr.Name); err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				// 运维（kubectl certificate approve）或另一次 repair 已经裁决。
				continue
			}
			return approved, rejected, fmt.Errorf("failed to approve serving CSR %s: %w", csr.Name, err)
		}
		approved++
	}
	return approved, rejected, nil
}

// approveCSR 通过 approval 子资源写入 Approved 条件。
// 需要 certificatesigningrequests/approval 的 update 权限（cluster-admin 具备）。
func approveCSR(ctx context.Context, client kubernetes.Interface, name string) error {
	_, err := client.CertificatesV1().CertificateSigningRequests().UpdateApproval(ctx, name,
		&certificatesv1.CertificateSigningRequest{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: certificatesv1.CertificateSigningRequestStatus{
				Conditions: []certificatesv1.CertificateSigningRequestCondition{{
					Type:    certificatesv1.CertificateApproved,
					Status:  corev1.ConditionTrue,
					Reason:  "KphaseServingCSRApproval",
					Message: "Approved by kphase: kubelet serving CSR matched the Node object",
				}},
			},
		}, metav1.UpdateOptions{})
	return err
}

// validateServingCSR 是批准前的全部校验，返回不通过的原因。
//
//  1. 请求者必须是 system:node:<name>，且 CSR 内容（CN/O）与之一致——kubelet 用
//     自己的客户端证书发起请求，这是“确实是这台 kubelet”的证明；
//  2. CSR 必须能自洽验签（spec.request 没有被篡改）；
//  3. Node 对象必须存在；
//  4. DNS SAN 只能是 localhost、节点名本身或 Node 上报的 hostname/DNS 地址；
//     不能是 wildcard、任意子域或 Kubernetes Service 的 DNS 名；
//  5. IP SAN 必须属于 Node 对象上报的地址或它的 podCIDR，且不能落在
//     Service CIDR 内（Node 的 status.addresses 是节点自报的，不能当信任根）。
//
// 不能只在有 IP SAN 时才查 Node：bootstrap token 能换到任意 CN 的
// nodeclient 证书，若允许无 IP 的任意 DNS-only CSR，就能取得
// kubernetes.default.svc 等集群 CA 签发的服务证书。所有 CSR 都必须与
// 已存在的 Node 对象和受控 SAN 严格绑定。
func (c *ClientNodeClient) validateServingCSR(ctx context.Context, csr *certificatesv1.CertificateSigningRequest) (string, bool) {
	name, ok := strings.CutPrefix(csr.Spec.Username, "system:node:")
	if !ok || name == "" {
		return "requester is not system:node:<node name>", false
	}
	block, _ := pem.Decode(csr.Spec.Request)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return "spec.request is not a PEM CERTIFICATE REQUEST", false
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return "failed to parse CSR: " + err.Error(), false
	}
	if err := req.CheckSignature(); err != nil {
		return "CSR signature self-check failed: " + err.Error(), false
	}
	if req.Subject.CommonName != nodeUser(name) {
		return fmt.Sprintf("CSR CN %q does not match requester %q", req.Subject.CommonName, csr.Spec.Username), false
	}
	if len(req.Subject.Organization) != 1 || req.Subject.Organization[0] != constants.GroupSystemNodes {
		return fmt.Sprintf("CSR Organization %v must be exactly [%s]", req.Subject.Organization, constants.GroupSystemNodes), false
	}
	node, err := c.Client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Sprintf("node %s is not registered yet; cannot verify serving CSR", name), false
	}
	if err != nil {
		return "failed to read Node object: " + err.Error(), false
	}

	allowedDNS := nodeDNSNames(node)
	for _, dns := range req.DNSNames {
		normalized := normalizeDNSName(dns)
		if normalized == "localhost" {
			continue
		}
		if normalized == "" || strings.Contains(normalized, "*") {
			return fmt.Sprintf("invalid DNS SAN %q: wildcard and empty names are not allowed", dns), false
		}
		if isClusterServiceDNSName(normalized) {
			return fmt.Sprintf("DNS SAN %q is a Kubernetes Service name and cannot be used for a kubelet serving certificate", dns), false
		}
		if !allowedDNS[normalized] {
			return fmt.Sprintf("DNS SAN %q is not a name or address of node %s (%v)", dns, name, sortedKeys(allowedDNS)), false
		}
	}

	allowed := nodeIPs(node)
	_, podCIDR, _ := net.ParseCIDR(node.Spec.PodCIDR)
	_, serviceCIDR, err := net.ParseCIDR(c.serviceCIDR())
	if err != nil {
		return "invalid serviceCIDR configuration: " + err.Error(), false
	}
	for _, ip := range req.IPAddresses {
		if serviceCIDR != nil && serviceCIDR.Contains(ip) {
			return fmt.Sprintf("IP SAN %s falls within the Service CIDR %s and cannot be used for a kubelet serving certificate", ip, serviceCIDR), false
		}
		if allowed[ip.String()] || (podCIDR != nil && podCIDR.Contains(ip)) {
			continue
		}
		return fmt.Sprintf("IP SAN %s is not among node %s addresses %v or in podCIDR %q", ip, name, node.Status.Addresses, node.Spec.PodCIDR), false
	}
	return "", true
}

// normalizeDNSName 把 DNS SAN/Node 名称规范化后比较；DNS 名称不区分大小写，
// 末尾的根点也不应影响匹配。
func normalizeDNSName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

// nodeDNSNames 返回 Node 可以证明的 serving DNS 名称：节点名，以及 Node
// 上报的 Hostname/InternalDNS/ExternalDNS。不再允许任意 name+"." 子域：
// 攻击者可把节点名取成 kubernetes 而申请 kubernetes.default.svc。
func nodeDNSNames(node *corev1.Node) map[string]bool {
	out := map[string]bool{}
	if name := normalizeDNSName(node.Name); name != "" {
		out[name] = true
	}
	for _, addr := range node.Status.Addresses {
		switch addr.Type {
		case corev1.NodeHostName, corev1.NodeInternalDNS, corev1.NodeExternalDNS:
			if name := normalizeDNSName(addr.Address); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

// isClusterServiceDNSName 识别 Kubernetes Service 的常见 DNS 写法：
// kubernetes[.default[.svc[.<domain>]]] 以及 <svc>.<ns>.svc[.<domain>]。
// 即使攻击者注册一个同名 Node，也不能给它签 serving 证书。
func isClusterServiceDNSName(name string) bool {
	name = normalizeDNSName(name)
	if name == "kubernetes" || strings.HasPrefix(name, "kubernetes.") {
		return true
	}
	// Service 的常见写法是 <svc>.<ns>.svc[.<clusterDomain>]；也覆盖
	// kubernetes.default/.svc 等短名。不能简单把整个 clusterDomain 后缀都
	// 拒绝：合法的 Node 名/主机名本身也可能是该域下的 FQDN。
	return strings.HasSuffix(name, ".svc") || strings.Contains(name, ".svc.")
}

func (c *ClientNodeClient) serviceCIDR() string {
	if c != nil && strings.TrimSpace(c.ServiceCIDR) != "" {
		return c.ServiceCIDR
	}
	return constants.DefaultServiceCIDR
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// nodeIPs 返回 Node 对象上报的全部 IP 地址。
func nodeIPs(node *corev1.Node) map[string]bool {
	out := map[string]bool{}
	for _, addr := range node.Status.Addresses {
		if net.ParseIP(addr.Address) != nil {
			out[addr.Address] = true
		}
	}
	return out
}

func nodeUser(name string) string { return "system:node:" + name }
