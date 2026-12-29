package cert_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/cli"
	"github.com/onmk613/kphase/internal/cli/clitest"
	"github.com/onmk613/kphase/internal/jsonx"
	pkipkg "github.com/onmk613/kphase/internal/pki"
)

// TestPKIShowJSON 覆盖只读证书查看的 JSON 输出与链解析。
func TestPKIShowJSON(t *testing.T) {
	ca, err := pkipkg.NewCA("show-ca", pkipkg.ECDSAP256, 0)
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	issued, err := ca.Issue(pkipkg.CertConfig{
		CommonName: "etcd-1",
		DNSNames:   []string{"etcd-1.example.com"},
		Usages:     pkipkg.UsageServerClient,
		Validity:   time.Hour,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	cert, key := issued.Cert, issued.Key
	dir := t.TempDir()
	certPath := filepath.Join(dir, "etcd-1.crt")
	keyPath := filepath.Join(dir, "etcd-1.key")
	if err := pkipkg.WriteCertAndKey(certPath, keyPath, cert, key); err != nil {
		t.Fatalf("WriteCertAndKey: %v", err)
	}
	out, err := clitest.ExecuteRoot(t, cli.NewRootCmd, "cert", "pki", "show", certPath, "--output", "json")
	if err != nil {
		t.Fatalf("pki show: %v\n%s", err, out)
	}
	var infos []pkipkg.CertInfo
	if err := jsonx.Unmarshal([]byte(out), &infos); err != nil {
		t.Fatalf("JSON: %v\n%s", err, out)
	}
	if len(infos) != 1 {
		t.Fatalf("certificates = %d", len(infos))
	}
	if infos[0].Subject == "" || len(infos[0].DNSNames) != 1 || infos[0].Fingerprint == "" {
		t.Fatalf("info = %+v", infos[0])
	}
}
