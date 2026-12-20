package kubeconfig

import (
	"fmt"
	"os"
	"path/filepath"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/onmk613/kphase/internal/pki"
)

// ClientIdentity 返回 kubeconfig 当前上下文的实际客户端身份。
// 有客户端证书时以证书 CN 为准（context.AuthInfo 只是条目名，不能证明
// 证书真实身份）；只有令牌凭据时无法离线解析身份，回退到条目名。
func ClientIdentity(cfg *clientcmdapi.Config, configPath string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("%s: kubeconfig is empty", configPath)
	}
	ctx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok || ctx == nil {
		return "", fmt.Errorf("%s: current context is missing", configPath)
	}
	auth, ok := cfg.AuthInfos[ctx.AuthInfo]
	if !ok || auth == nil {
		return "", fmt.Errorf("%s: user %q is missing", configPath, ctx.AuthInfo)
	}
	certPEM := auth.ClientCertificateData
	if len(certPEM) == 0 && auth.ClientCertificate != "" {
		certPath := auth.ClientCertificate
		if !filepath.IsAbs(certPath) {
			certPath = filepath.Join(filepath.Dir(configPath), certPath)
		}
		data, err := os.ReadFile(certPath)
		if err != nil {
			return "", fmt.Errorf("%s: failed to read client certificate: %w", configPath, err)
		}
		certPEM = data
	}
	if len(certPEM) > 0 {
		certs, err := pki.ParseCertsPEM(certPEM)
		if err != nil || len(certs) == 0 {
			return "", fmt.Errorf("%s: cannot parse client certificate: %w", configPath, err)
		}
		return certs[0].Subject.CommonName, nil
	}
	if auth.Token == "" && auth.TokenFile == "" {
		return "", fmt.Errorf("%s: user %q has no client certificate or token", configPath, ctx.AuthInfo)
	}
	return ctx.AuthInfo, nil
}
