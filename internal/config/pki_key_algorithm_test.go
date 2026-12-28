package config

import "testing"

func TestValidatePKIKeyAlgorithm(t *testing.T) {
	for _, alg := range KeyAlgorithms {
		t.Run(alg, func(t *testing.T) {
			c := DefaultCluster()
			c.ControlPlane.PKI.KeyAlgorithm = alg
			if res := Validate(c); !res.OK() {
				t.Fatalf("keyAlgorithm=%q 应通过校验: %v", alg, res.Err())
			}
		})
	}
	for _, alg := range []string{"rsa1024", "ecdsa-p521", "ed25519", "RSA2048"} {
		t.Run(alg, func(t *testing.T) {
			c := DefaultCluster()
			c.ControlPlane.PKI.KeyAlgorithm = alg
			wantFieldError(t, c, "controlPlane.pki.keyAlgorithm")
		})
	}
}
