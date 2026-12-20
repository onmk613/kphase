package pki

import (
	"errors"
	"fmt"
	"time"
)

// 包内可判定的错误。它们只在包内用 %w 包装、供 errors.Is 判定，不对外导出：
// 全仓库没有任何调用方用 errors.Is 判断它们，调用方只需要可读的错误文本。
// 删除它们会降低判定精度，因此保留为未导出的哨兵。
var (
	// errNoCA 表示 CA 对象不完整（缺少证书或私钥）。
	errNoCA = errors.New("incomplete CA material")
	// errNoCertificate 表示缺少证书。
	errNoCertificate = errors.New("certificate is missing")
	// errNoPrivateKey 表示缺少私钥。
	errNoPrivateKey = errors.New("private key is missing")
	// errNoPublicKey 表示缺少公钥。
	errNoPublicKey = errors.New("public key is missing")
	// errKeyMismatch 表示证书公钥与私钥不匹配。
	errKeyMismatch = errors.New("certificate and private key do not match")
	// errNotCA 表示证书不是 CA。
	errNotCA = errors.New("certificate is not a CA")
	// errCertExpired 表示证书已过期。
	errCertExpired = errors.New("certificate has expired")
	// errUnknownAlgorithm 表示配置了不支持的密钥算法。
	errUnknownAlgorithm = errors.New("unsupported key algorithm")
	// errSigningFailed 表示 x509 签名失败。
	errSigningFailed = errors.New("failed to sign certificate")
)

// 以下函数把上下文拼进哨兵错误。所有错误只包含路径、CN 与算法名，
// 绝不包含私钥字节或 PEM 内容。

func errEmptyCommonName() error {
	return errors.New("certificate CN must not be empty")
}

func errUnsupportedAlgorithm(alg string) error {
	return fmt.Errorf("%w: %q", errUnknownAlgorithm, alg)
}

func errSignFailed(err error) error {
	return fmt.Errorf("%w: %v", errSigningFailed, err)
}

func errSerialFailed(err error) error {
	return fmt.Errorf("failed to generate certificate serial number: %w", err)
}

func notCAError(cn string) error {
	return fmt.Errorf("%w: %q", errNotCA, cn)
}

func keyMismatchError(cn string) error {
	return fmt.Errorf("%w: the certificate and private key for %q do not match", errKeyMismatch, cn)
}

func errCAExpired(cn string, notAfter time.Time) error {
	return fmt.Errorf("%w: CA %q expired at %s", errCertExpired, cn, notAfter.Format(time.RFC3339))
}
