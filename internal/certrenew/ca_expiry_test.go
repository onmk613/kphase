package certrenew

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
)

// TestLocalSkipsCertificatesAtCAExpiryCap 固定：CA 只剩 10 天时，刚签出的叶子
// 有效期已被钳制到 CA 到期时间。连续两次 Local 都必须跳过它，不重签、不重启，
// 并在报告中提示只能轮换 CA。
func TestLocalSkipsCertificatesAtCAExpiryCap(t *testing.T) {
	f := newCAFixture(t)
	shortCA, err := pki.NewCA("kubernetes-ca", pki.ECDSAP256, 10*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := shortCA.WriteToDisk(f.paths.CertPath(constants.CACertName), f.paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
	f.cas["kubernetes-ca"] = shortCA
	certPath := installLeaf(t, f, apiserverLeaf())
	leaf, err := pki.LoadCertificate(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if !leaf.NotAfter.Equal(shortCA.Cert.NotAfter) {
		t.Fatalf("leaf NotAfter = %s, want clamped to CA expiry %s", leaf.NotAfter, shortCA.Cert.NotAfter)
	}

	opts := testOptions(t, f.paths, testCluster(t))
	restarter := &fakeRestarter{}
	opts.Restarter = restarter
	before := fingerprintOfFile(t, certPath)

	for round := 0; round < 2; round++ {
		report, err := Local(context.Background(), opts)
		if err != nil {
			t.Fatalf("round %d Local: %v", round, err)
		}
		if report.Renewed != 0 || report.Failed != 0 || report.Skipped != 1 {
			t.Fatalf("round %d report: renewed=%d failed=%d skipped=%d results=%+v", round, report.Renewed, report.Failed, report.Skipped, report.Results)
		}
		if restarter.calls != 0 {
			t.Fatalf("round %d 不应重启组件: %+v", round, restarter)
		}
		if after := fingerprintOfFile(t, certPath); after != before {
			t.Fatalf("round %d 不应重签证书", round)
		}
		if round == 1 {
			joined := strings.Join([]string{report.Results[0].Skipped, strings.Join(report.Notes, " ")}, " ")
			if !strings.Contains(joined, "CA") || !strings.Contains(joined, "rotate") {
				t.Fatalf("终态报告必须提示只能轮换 CA: %q", joined)
			}
		}
	}

	// 显式 --force 不受终态跳过影响：仍按操作者要求重签（有效期留在 CA 上限）。
	opts.Force = true
	forced, err := Local(context.Background(), opts)
	if err != nil {
		t.Fatalf("forced Local: %v", err)
	}
	if forced.Renewed != 1 || restarter.calls != 1 {
		t.Fatalf("--force 必须重签并重启: renewed=%d restarter=%+v", forced.Renewed, restarter)
	}
}

// TestLocalRenewsWhileCAStillExtends 固定：CA 剩余 10 天但叶子只到 5 天时，
// 重签仍能把有效期延长到 CA 到期时间，必须照常续期并重启；之后再运行则收敛。
func TestLocalRenewsWhileCAStillExtends(t *testing.T) {
	f := newCAFixture(t)
	shortCA, err := pki.NewCA("kubernetes-ca", pki.ECDSAP256, 10*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := shortCA.WriteToDisk(f.paths.CertPath(constants.CACertName), f.paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
	f.cas["kubernetes-ca"] = shortCA
	leaf := expiringLeaf()
	leaf.validity = 5 * 24 * time.Hour
	certPath := installLeaf(t, f, leaf)

	opts := testOptions(t, f.paths, testCluster(t))
	restarter := &fakeRestarter{}
	opts.Restarter = restarter
	report, err := Local(context.Background(), opts)
	if err != nil {
		t.Fatalf("Local: %v", err)
	}
	if report.Renewed != 1 || report.Failed != 0 {
		t.Fatalf("CA 仍可延长时必须续期: %+v", report.Results)
	}
	if restarter.calls != 1 {
		t.Fatalf("续期后应重启一次，实际 %d 次", restarter.calls)
	}
	renewed, err := pki.LoadCertificate(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if !renewed.NotAfter.Equal(shortCA.Cert.NotAfter) {
		t.Fatalf("续期后 NotAfter = %s，期望到 CA 到期上限 %s", renewed.NotAfter, shortCA.Cert.NotAfter)
	}

	// 到达 CA 上限后的下一次运行必须跳过，不再重启。
	report, err = Local(context.Background(), opts)
	if err != nil {
		t.Fatalf("second Local: %v", err)
	}
	if report.Renewed != 0 || report.Skipped != 1 || restarter.calls != 1 {
		t.Fatalf("到达 CA 上限后应跳过且不重启: renewed=%d skipped=%d restarter=%+v", report.Renewed, report.Skipped, restarter)
	}
}
