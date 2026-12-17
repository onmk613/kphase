package certs

import (
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/pki"
)

func TestKeyAlgorithmFromConfig(t *testing.T) {
	if _, err := toKeyAlgorithm("bogus"); err == nil {
		t.Fatal("未知算法必须报错")
	}
	if alg, err := toKeyAlgorithm(clusterconfig.KeyAlgorithmECDSAP256); err != nil || alg != pki.ECDSAP256 {
		t.Fatalf("ecdsa-p256 映射错误: %v %v", alg, err)
	}
	if alg, err := toKeyAlgorithm(""); err != nil || alg != pki.RSA2048 {
		t.Fatalf("空值应使用 rsa2048: %v %v", alg, err)
	}
}
