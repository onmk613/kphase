package certs_test

import (
	"testing"

	"github.com/onmk613/kphase/internal/join/certs"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, encoded, err := certs.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := certs.DecodeKey(encoded)
	if err != nil || string(decoded) != string(key) {
		t.Fatalf("DecodeKey round trip: %v", err)
	}
	ciphertext, err := certs.Encrypt(bundle, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := certs.Decrypt(ciphertext, key)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got.ClusterID != "c" || len(got.Files) != len(bundle.Files) {
		t.Fatalf("解密结果不一致: %+v", got)
	}
}

func TestDecryptWrongKeyOrTamperFails(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := certs.GenerateKey()
	other, _, _ := certs.GenerateKey()
	ciphertext, err := certs.Encrypt(bundle, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := certs.Decrypt(ciphertext, other); err == nil {
		t.Fatal("错误的 key 必须解密失败")
	}
	tampered := append([]byte(nil), ciphertext...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := certs.Decrypt(tampered, key); err == nil {
		t.Fatal("被篡改的密文必须解密失败")
	}
}
