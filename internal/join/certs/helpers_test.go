package certs_test

import (
	"os"
	"path/filepath"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/join/certs"
)

func testPaths(t *testing.T) constants.Paths {
	t.Helper()
	return constants.Paths{Root: t.TempDir()}
}

func writeRequired(t *testing.T, paths constants.Paths) {
	t.Helper()
	files := map[string]string{
		certs.FileCACert:            "ca",
		"pki/ca.key":                "ca-key",
		"pki/front-proxy-ca.crt":    "fp-ca",
		"pki/front-proxy-ca.key":    "fp-key",
		"pki/etcd/ca.crt":           "etcd-ca",
		"pki/etcd/ca.key":           "etcd-ca-key",
		certs.FileServiceAccountPub: "sa-pub",
		certs.FileServiceAccountKey: "sa-key",
		certs.FileEncryptionConfig:  "encryption-config",
	}
	for key, content := range files {
		target, err := certs.TargetPath(paths, key)
		if err != nil {
			t.Fatalf("TargetPath(%s): %v", key, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stackedCluster() *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	return c
}
