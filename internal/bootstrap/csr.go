package bootstrap

import certificatesv1 "k8s.io/api/certificates/v1"

// 已知的 signer 名称。
const (
	// SignerKubeletServing 签发 kubelet 服务端证书。
	SignerKubeletServing = "kubernetes.io/kubelet-serving"
)

// IsDecided 报告 CSR 是否已经有最终状态；nil 视为未决定。
func IsDecided(csr *certificatesv1.CertificateSigningRequest) bool {
	if csr == nil {
		return false
	}
	for _, c := range csr.Status.Conditions {
		if c.Type == certificatesv1.CertificateApproved || c.Type == certificatesv1.CertificateDenied || c.Type == certificatesv1.CertificateFailed {
			return true
		}
	}
	return false
}
