package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
)

// TestKeyAlgorithmMirrorsV1 锁定 pki 与 v1 的算法字符串一致，
// 这样 cluster.yaml 的 controlPlane.pki.keyAlgorithm 可以直接交给本包。
func TestKeyAlgorithmMirrorsV1(t *testing.T) {
	tests := []struct {
		name string
		got  KeyAlgorithm
		want string
	}{
		{name: "rsa2048", got: RSA2048, want: clusterconfig.KeyAlgorithmRSA2048},
		{name: "rsa3072", got: RSA3072, want: clusterconfig.KeyAlgorithmRSA3072},
		{name: "rsa4096", got: RSA4096, want: clusterconfig.KeyAlgorithmRSA4096},
		{name: "ecdsa-p256", got: ECDSAP256, want: clusterconfig.KeyAlgorithmECDSAP256},
		{name: "ecdsa-p384", got: ECDSAP384, want: clusterconfig.KeyAlgorithmECDSAP384},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if string(tt.got) != tt.want {
				t.Errorf("算法常量 = %q, config 中的值 = %q", tt.got, tt.want)
			}
		})
	}
	if DefaultKeyAlgorithm != RSA2048 {
		t.Errorf("DefaultKeyAlgorithm = %q, 期望 %q", DefaultKeyAlgorithm, RSA2048)
	}
}

func TestKeyAlgorithmValid(t *testing.T) {
	tests := []struct {
		name string
		alg  KeyAlgorithm
		want bool
	}{
		{name: "rsa2048", alg: RSA2048, want: true},
		{name: "rsa3072", alg: RSA3072, want: true},
		{name: "rsa4096", alg: RSA4096, want: true},
		{name: "ecdsa-p256", alg: ECDSAP256, want: true},
		{name: "ecdsa-p384", alg: ECDSAP384, want: true},
		{name: "empty", alg: "", want: false},
		{name: "unknown", alg: "ed25519", want: false},
		{name: "rsa1024", alg: "rsa1024", want: false},
		{name: "ecdsa-p521", alg: "ecdsa-p521", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.alg.Valid(); got != tt.want {
				t.Fatalf("Valid() = %v, 期望 %v", got, tt.want)
			}
		})
	}
}

func TestKeyAlgorithmNewPrivateKey(t *testing.T) {
	tests := []struct {
		name      string
		alg       KeyAlgorithm
		wantRSA   int
		wantCurve elliptic.Curve
		wantErr   bool
	}{
		{name: "rsa2048", alg: RSA2048, wantRSA: 2048},
		{name: "rsa3072", alg: RSA3072, wantRSA: 3072},
		{name: "rsa4096", alg: RSA4096, wantRSA: 4096},
		{name: "ecdsa-p256", alg: ECDSAP256, wantCurve: elliptic.P256()},
		{name: "ecdsa-p384", alg: ECDSAP384, wantCurve: elliptic.P384()},
		{name: "空算法视为默认", alg: "", wantErr: true},
		{name: "未知算法", alg: KeyAlgorithm("ed25519"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signer, err := tt.alg.NewPrivateKey()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望错误，得到 %T", signer)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewPrivateKey() 失败: %v", err)
			}
			switch {
			case tt.wantRSA > 0:
				key, ok := signer.(*rsa.PrivateKey)
				if !ok {
					t.Fatalf("类型 = %T, 期望 *rsa.PrivateKey", signer)
				}
				if bits := key.N.BitLen(); bits != tt.wantRSA {
					t.Fatalf("RSA 位数 = %d, 期望 %d", bits, tt.wantRSA)
				}
			case tt.wantCurve != nil:
				key, ok := signer.(*ecdsa.PrivateKey)
				if !ok {
					t.Fatalf("类型 = %T, 期望 *ecdsa.PrivateKey", signer)
				}
				if key.Curve.Params().Name != tt.wantCurve.Params().Name {
					t.Fatalf("曲线 = %q, 期望 %q", key.Curve.Params().Name, tt.wantCurve.Params().Name)
				}
			default:
				t.Fatalf("测试用例缺少期望类型: %s", tt.name)
			}
		})
	}
}

func TestKeyAlgorithmOf(t *testing.T) {
	keys := make(map[KeyAlgorithm]crypto.Signer, len(testKeyAlgorithms))
	for _, alg := range testKeyAlgorithms {
		key, err := alg.NewPrivateKey()
		if err != nil {
			t.Fatalf("%s: NewPrivateKey() 失败: %v", alg, err)
		}
		keys[alg] = key
	}
	_, edKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	ecP521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		key     crypto.Signer
		want    KeyAlgorithm
		wantErr bool
	}{
		{name: "rsa2048", key: keys[RSA2048], want: RSA2048},
		{name: "rsa3072", key: keys[RSA3072], want: RSA3072},
		{name: "rsa4096", key: keys[RSA4096], want: RSA4096},
		{name: "ecdsa-p256", key: keys[ECDSAP256], want: ECDSAP256},
		{name: "ecdsa-p384", key: keys[ECDSAP384], want: ECDSAP384},
		{name: "rsa1024 不支持", key: rsa1024, wantErr: true},
		{name: "ecdsa-p521 不支持", key: ecP521, wantErr: true},
		{name: "ed25519", key: edKey, wantErr: true},
		{name: "nil", key: nil, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := keyAlgorithmOf(tt.key)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望错误，得到 %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("keyAlgorithmOf() 失败: %v", err)
			}
			if got != tt.want {
				t.Fatalf("keyAlgorithmOf() = %q, 期望 %q", got, tt.want)
			}
		})
	}
}

func TestEncodeKeyPEMAndParsePrivateKeyPEM(t *testing.T) {
	rsaKey, err := RSA2048.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ECDSAP256.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	rsaPEM, err := encodeKeyPEM(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM, err := encodeKeyPEM(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	if block, _ := pem.Decode(rsaPEM); block == nil || block.Type != "PRIVATE KEY" {
		t.Fatalf("RSA 私钥 PEM 类型应为 PKCS#8 PRIVATE KEY，实际 %+v", block)
	}
	pkcs1PEM := pemBlock("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey.(*rsa.PrivateKey)))
	sec1DER, err := x509.MarshalECPrivateKey(ecKey.(*ecdsa.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	sec1PEM := pemBlock("EC PRIVATE KEY", sec1DER)
	cert, err := x509.ParseCertificate(selfSigned(t, ecKey, testCertTemplate("mixed", time.Now().Add(-time.Hour), time.Now().Add(time.Hour)), nil, nil))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		in      []byte
		wantPub crypto.PublicKey
		wantErr bool
	}{
		{name: "pkcs8 rsa", in: rsaPEM, wantPub: rsaKey.Public()},
		{name: "pkcs8 ecdsa", in: ecPEM, wantPub: ecKey.Public()},
		{name: "pkcs1 rsa", in: pkcs1PEM, wantPub: rsaKey.Public()},
		{name: "sec1 ecdsa", in: sec1PEM, wantPub: ecKey.Public()},
		{
			name:    "证书块在前也能找到私钥",
			in:      append(EncodeCertPEM(cert), ecPEM...),
			wantPub: ecKey.Public(),
		},
		{name: "空输入", in: nil, wantErr: true},
		{name: "只有证书", in: EncodeCertPEM(cert), wantErr: true},
		{name: "被篡改的私钥", in: tamper(rsaPEM), wantErr: true},
		{name: "非 PEM", in: []byte("not a pem"), wantErr: true},
		{name: "加密私钥不支持", in: pemBlock("ENCRYPTED PRIVATE KEY", []byte("x")), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signer, err := parsePrivateKeyPEM(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望错误，得到 %T", signer)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePrivateKeyPEM() 失败: %v", err)
			}
			if !publicKeysEqual(signer.Public(), tt.wantPub) {
				t.Fatalf("解析出的公钥与期望不一致")
			}
		})
	}

	if _, err := encodeKeyPEM(nil); err == nil {
		t.Fatal("encodeKeyPEM(nil) 期望错误")
	}
}

func TestEncodeCertPEMAndParseCertsPEM(t *testing.T) {
	ca := cloneCA(t, ECDSAP256)
	issued, err := ca.Issue(CertConfig{CommonName: "leaf", Validity: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	leaf := issued.Cert
	leafPEM := EncodeCertPEM(leaf)
	caPEM := EncodeCertPEM(ca.Cert)

	tests := []struct {
		name    string
		in      []byte
		wantLen int
		wantErr bool
	}{
		{name: "单证书", in: leafPEM, wantLen: 1},
		{name: "多证书", in: append(append([]byte(nil), leafPEM...), caPEM...), wantLen: 2},
		{name: "空输入", in: nil, wantErr: true},
		{name: "被篡改", in: tamper(leafPEM), wantErr: true},
		{name: "只有私钥块", in: mustKeyPEM(t), wantErr: true},
		{name: "非 PEM", in: []byte("garbage"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certs, err := ParseCertsPEM(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望错误，得到 %d 张证书", len(certs))
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCertsPEM() 失败: %v", err)
			}
			if len(certs) != tt.wantLen {
				t.Fatalf("证书数量 = %d, 期望 %d", len(certs), tt.wantLen)
			}
			for _, cert := range certs {
				if cert.Subject.CommonName == "" {
					t.Fatalf("解析出的证书缺少 CN")
				}
			}
		})
	}

	if got := EncodeCertPEM(nil); got != nil {
		t.Fatalf("EncodeCertPEM(nil) = %q, 期望 nil", got)
	}
	if got := EncodeCertPEM(&x509.Certificate{}); got != nil {
		t.Fatalf("EncodeCertPEM(无 DER) = %q, 期望 nil", got)
	}
}

func mustKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ECDSAP256.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodeKeyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestEncodeparsePublicKeyPEM(t *testing.T) {
	rsaKey, err := RSA2048.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ECDSAP256.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, err := encodePublicKeyPEM(rsaKey.Public())
	if err != nil {
		t.Fatal(err)
	}
	ecPub, err := encodePublicKeyPEM(ecKey.Public())
	if err != nil {
		t.Fatal(err)
	}
	pkcs1Pub := pemBlock("RSA PUBLIC KEY", x509.MarshalPKCS1PublicKey(rsaKey.Public().(*rsa.PublicKey)))
	tests := []struct {
		name    string
		in      []byte
		want    crypto.PublicKey
		wantErr bool
	}{
		{name: "pkix rsa", in: rsaPub, want: rsaKey.Public()},
		{name: "pkix ecdsa", in: ecPub, want: ecKey.Public()},
		{name: "pkcs1 rsa", in: pkcs1Pub, want: rsaKey.Public()},
		{name: "空", in: nil, wantErr: true},
		{name: "被篡改", in: tamper(rsaPub), wantErr: true},
		{name: "私钥块", in: mustKeyPEM(t), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pub, err := parsePublicKeyPEM(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("期望错误，得到 %T", pub)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePublicKeyPEM() 失败: %v", err)
			}
			if !publicKeysEqual(pub, tt.want) {
				t.Fatalf("公钥不一致")
			}
		})
	}
	if _, err := encodePublicKeyPEM(nil); err == nil {
		t.Fatal("encodePublicKeyPEM(nil) 期望错误")
	}
}

func TestErrorsDoNotLeakKeyMaterial(t *testing.T) {
	key, err := ECDSAP256.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := encodeKeyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		t.Fatal("私钥 PEM 解析失败")
	}
	needle := base64.StdEncoding.EncodeToString(block.Bytes[:12])

	_, errParse := parsePrivateKeyPEM(tamper(keyPEM))
	if errParse == nil {
		t.Fatal("期望解析被篡改的私钥失败")
	}
	for name, err := range map[string]error{"tampered": errParse} {
		if strings.Contains(err.Error(), needle) {
			t.Fatalf("%s 错误信息泄露了私钥材料: %v", name, err)
		}
		if strings.Contains(err.Error(), "BEGIN") {
			t.Fatalf("%s 错误信息包含 PEM 内容: %v", name, err)
		}
	}
}
