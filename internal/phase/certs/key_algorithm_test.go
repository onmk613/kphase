package certs

import (
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/pki"
)

func TestKeyAlgorithmFromConfig(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want pki.KeyAlgorithm
	}{
		{name: "空值使用默认", in: "", want: pki.RSA2048},
		{name: "rsa2048", in: clusterconfig.KeyAlgorithmRSA2048, want: pki.RSA2048},
		{name: "rsa3072", in: clusterconfig.KeyAlgorithmRSA3072, want: pki.RSA3072},
		{name: "rsa4096", in: clusterconfig.KeyAlgorithmRSA4096, want: pki.RSA4096},
		{name: "ecdsa-p256", in: clusterconfig.KeyAlgorithmECDSAP256, want: pki.ECDSAP256},
		{name: "ecdsa-p384", in: clusterconfig.KeyAlgorithmECDSAP384, want: pki.ECDSAP384},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			alg, err := toKeyAlgorithm(tt.in)
			if err != nil {
				t.Fatalf("toKeyAlgorithm(%q) 失败: %v", tt.in, err)
			}
			if alg != tt.want {
				t.Fatalf("toKeyAlgorithm(%q) = %q, 期望 %q", tt.in, alg, tt.want)
			}
		})
	}
	for _, bad := range []string{"bogus", "rsa1024", "ecdsa-p521", "ed25519"} {
		if _, err := toKeyAlgorithm(bad); err == nil {
			t.Errorf("toKeyAlgorithm(%q) 必须报错", bad)
		}
	}
}
