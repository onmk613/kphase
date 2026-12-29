package cert_test

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli"
	"github.com/onmk613/kphase/internal/cli/clitest"
)

func TestCertRenewNonInteractiveAborts(t *testing.T) {
	out, err := clitest.ExecuteRoot(t, cli.NewRootCmd, "cert", "renew", "--data-dir", t.TempDir())
	if err == nil {
		t.Fatalf("non-interactive renew must abort:\n%s", out)
	}
	if !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
}

// TestCertRenewRejectsUnknownCert 固定 --cert 的可用值校验。
func TestCertRenewRejectsUnknownCert(t *testing.T) {
	out, err := clitest.ExecuteRoot(t, cli.NewRootCmd, "cert", "renew", "--cert", "nope", "--assume-yes", "--data-dir", t.TempDir())
	if err == nil {
		t.Fatalf("unknown --cert must fail:\n%s", out)
	}
	if !strings.Contains(err.Error(), "unknown certificate") {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
}
