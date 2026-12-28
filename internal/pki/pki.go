package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
)

// KeyAlgorithm 是证书私钥的生成算法。
// 取值与 kphase/internal/config 中的 KeyAlgorithm* 常量完全一致，
// 这样 API 配置可以直接喂给本包。
type KeyAlgorithm string

const (
	// RSA2048 是默认算法，对应 clusterconfig.KeyAlgorithmRSA2048。
	RSA2048 KeyAlgorithm = "rsa2048"
	// RSA3072 对应 clusterconfig.KeyAlgorithmRSA3072。
	RSA3072 KeyAlgorithm = "rsa3072"
	// RSA4096 对应 clusterconfig.KeyAlgorithmRSA4096。
	RSA4096 KeyAlgorithm = "rsa4096"
	// ECDSAP256 对应 clusterconfig.KeyAlgorithmECDSAP256。
	ECDSAP256 KeyAlgorithm = "ecdsa-p256"
	// ECDSAP384 对应 clusterconfig.KeyAlgorithmECDSAP384。
	ECDSAP384 KeyAlgorithm = "ecdsa-p384"
	// DefaultKeyAlgorithm 是未显式配置时使用的算法。
	DefaultKeyAlgorithm = RSA2048
)

// PEM 块类型。
const (
	pemTypeCertificate = "CERTIFICATE"
	pemTypePrivateKey  = "PRIVATE KEY"
	pemTypeRSAPrivate  = "RSA PRIVATE KEY"
	pemTypeECPrivate   = "EC PRIVATE KEY"
	pemTypePublicKey   = "PUBLIC KEY"
)

// Valid 报告算法是否被本包支持。
func (a KeyAlgorithm) Valid() bool {
	switch a {
	case RSA2048, RSA3072, RSA4096, ECDSAP256, ECDSAP384:
		return true
	default:
		return false
	}
}

// NewPrivateKey 按算法生成一个新的私钥。
func (a KeyAlgorithm) NewPrivateKey() (crypto.Signer, error) {
	switch a {
	case RSA2048, RSA3072, RSA4096:
		bits := 2048
		switch a {
		case RSA3072:
			bits = 3072
		case RSA4096:
			bits = 4096
		}
		key, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			return nil, fmt.Errorf("failed to generate RSA-%d private key: %w", bits, err)
		}
		return key, nil
	case ECDSAP256, ECDSAP384:
		curve := elliptic.P256()
		if a == ECDSAP384 {
			curve = elliptic.P384()
		}
		key, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("failed to generate %s private key: %w", a, err)
		}
		return key, nil
	default:
		return nil, fmt.Errorf("unsupported key algorithm %q: supported values are %s, %s, %s, %s, %s",
			string(a), RSA2048, RSA3072, RSA4096, ECDSAP256, ECDSAP384)
	}
}

// keyAlgorithmOf 返回私钥对应的算法，未知类型返回错误。
func keyAlgorithmOf(key crypto.Signer) (KeyAlgorithm, error) {
	switch k := key.(type) {
	case *rsa.PrivateKey:
		switch k.N.BitLen() {
		case 2048:
			return RSA2048, nil
		case 3072:
			return RSA3072, nil
		case 4096:
			return RSA4096, nil
		default:
			return "", fmt.Errorf("%w: RSA key is %d bits (supported: %s, %s, %s)",
				errUnknownAlgorithm, k.N.BitLen(), RSA2048, RSA3072, RSA4096)
		}
	case *ecdsa.PrivateKey:
		if k.Curve == nil || k.Curve.Params() == nil {
			return "", fmt.Errorf("%w: ECDSA key has no curve", errUnknownAlgorithm)
		}
		switch name := k.Curve.Params().Name; name {
		case "P-256":
			return ECDSAP256, nil
		case "P-384":
			return ECDSAP384, nil
		default:
			return "", fmt.Errorf("%w: ECDSA curve %q is not supported (supported: %s, %s)",
				errUnknownAlgorithm, name, ECDSAP256, ECDSAP384)
		}
	default:
		return "", fmt.Errorf("cannot infer key algorithm from %T", key)
	}
}

// EncodeCertPEM 把证书编码成 PEM。cert 为 nil 或缺少 DER 数据时返回 nil。
func EncodeCertPEM(cert *x509.Certificate) []byte {
	if cert == nil || len(cert.Raw) == 0 {
		return nil
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: cert.Raw})
}

// encodeKeyPEM 把私钥编码成 PKCS#8 PEM（RSA 与 ECDSA 统一格式）。
// 返回值只应写入 0600 的文件；调用方不得把它放进日志或错误信息。
func encodeKeyPEM(key crypto.Signer) ([]byte, error) {
	if key == nil {
		return nil, fmt.Errorf("private key is empty")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to encode PKCS#8 private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemTypePrivateKey, Bytes: der}), nil
}

// ParseCertsPEM 解析 PEM 中的所有证书，至少一个才算成功。
// 解析失败时返回的错误只包含 PEM 块类型与下标，不会回显输入内容。
func ParseCertsPEM(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != pemTypeCertificate {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse certificate %d: %w", len(certs)+1, err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("no %s PEM block found", pemTypeCertificate)
	}
	return certs, nil
}

// parsePrivateKeyPEM 解析 PEM 中的私钥，支持 PKCS#1、SEC1(EC) 与 PKCS#8。
// 文件里混有证书等其他块时会被跳过；找到第一个可解析的私钥即返回。
func parsePrivateKeyPEM(data []byte) (crypto.Signer, error) {
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case pemTypeRSAPrivate:
			key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("failed to parse PKCS#1 RSA private key: %w", err)
			}
			return key, nil
		case pemTypeECPrivate:
			key, err := x509.ParseECPrivateKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("failed to parse SEC1 EC private key: %w", err)
			}
			return key, nil
		case pemTypePrivateKey:
			key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("failed to parse PKCS#8 private key: %w", err)
			}
			signer, ok := key.(crypto.Signer)
			if !ok {
				return nil, fmt.Errorf("PKCS#8 private key type %T cannot sign", key)
			}
			switch signer.(type) {
			case *rsa.PrivateKey, *ecdsa.PrivateKey, ed25519.PrivateKey:
				return signer, nil
			default:
				return nil, fmt.Errorf("unsupported private key type %T", key)
			}
		default:
			continue
		}
	}
	return nil, fmt.Errorf("no usable private key PEM block found (supported: %s, %s, %s)",
		pemTypePrivateKey, pemTypeRSAPrivate, pemTypeECPrivate)
}

// encodePublicKeyPEM 把公钥编码成 PKIX PEM。
func encodePublicKeyPEM(pub crypto.PublicKey) ([]byte, error) {
	if pub == nil {
		return nil, fmt.Errorf("public key is empty")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("failed to encode public key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemTypePublicKey, Bytes: der}), nil
}

// parsePublicKeyPEM 解析 PKIX（"PUBLIC KEY"）或 PKCS#1（"RSA PUBLIC KEY"）公钥。
func parsePublicKeyPEM(data []byte) (crypto.PublicKey, error) {
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case pemTypePublicKey:
			pub, err := x509.ParsePKIXPublicKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("failed to parse PKIX public key: %w", err)
			}
			return pub, nil
		case "RSA PUBLIC KEY":
			pub, err := x509.ParsePKCS1PublicKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("failed to parse PKCS#1 public key: %w", err)
			}
			return pub, nil
		default:
			continue
		}
	}
	return nil, fmt.Errorf("no usable public key PEM block found (supported: %s, RSA PUBLIC KEY)", pemTypePublicKey)
}

// publicKeysEqual 比较两个公钥是否相同。
// 优先使用标准库的 Equal 方法（常量时间、区分曲线），
// 类型不支持时退化为 PKIX 编码的字节比较。
func publicKeysEqual(a, b crypto.PublicKey) bool {
	if a == nil || b == nil {
		return false
	}
	type equaler interface {
		Equal(crypto.PublicKey) bool
	}
	if eq, ok := a.(equaler); ok {
		return eq.Equal(b)
	}
	ab, errA := x509.MarshalPKIXPublicKey(a)
	bb, errB := x509.MarshalPKIXPublicKey(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

// readParse 读取文件并解析为 T；统一把"读取/解析"两段错误带上路径与中文类别。
func readParse[T any](path, label string, parse func([]byte) (T, error)) (T, error) {
	var zero T
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, fmt.Errorf("failed to read %s %s: %w", label, path, err)
	}
	v, err := parse(data)
	if err != nil {
		return zero, fmt.Errorf("failed to parse %s %s: %w", label, path, err)
	}
	return v, nil
}

// readCertsFile 读取并解析证书文件。
func readCertsFile(path string) ([]*x509.Certificate, error) {
	return readParse(path, "certificate", ParseCertsPEM)
}

// readKeyFile 读取并解析私钥文件。
func readKeyFile(path string) (crypto.Signer, error) {
	return readParse(path, "private key", parsePrivateKeyPEM)
}

// readPublicKeyFile 读取并解析公钥文件。
func readPublicKeyFile(path string) (crypto.PublicKey, error) {
	return readParse(path, "public key", parsePublicKeyPEM)
}
