package certs

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/pki"
)

func caExpiryRestarter(restarter *recordingRestarter) restartFunc {
	return func(ctx context.Context, c *phase.Context, components map[string]bool) error {
		if len(components) == 0 {
			return nil
		}
		return restarter.Restart(ctx, sortedNames(components))
	}
}

// TestShortLivedCAConvergesAtExpiryCap 固定：CA 只剩 10 天（在叶子的 30 天续期
// 窗口内）时，刚签出的叶子会被钳制到 CA 到期时间。连续 Check/Run 必须认为
// 该叶子是终态，而不是每天因为仍在“续期窗口内”而重签并重启。
func TestShortLivedCAConvergesAtExpiryCap(t *testing.T) {
	cluster, host := testCluster()
	cluster.ControlPlane.PKI.KeyAlgorithm = clusterconfig.KeyAlgorithmECDSAP256
	cluster.ControlPlane.PKI.CAValidity = clusterconfig.Duration(10 * 24 * time.Hour)
	cluster.ControlPlane.PKI.CertValidity = clusterconfig.Duration(10 * 24 * time.Hour)
	c := testContext(t, cluster, host)
	restarter := &recordingRestarter{}
	p := newTestPhase(caExpiryRestarter(restarter))
	ctx := context.Background()

	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	ca := parseCert(t, c.Paths.CertPath(constants.CACertName))
	leaf := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if !leaf.NotAfter.Equal(ca.NotAfter) {
		t.Fatalf("apiserver NotAfter = %s, want clamped to CA expiry %s", leaf.NotAfter, ca.NotAfter)
	}
	restarter.calls, restarter.components = 0, nil

	leafPath := c.Paths.CertPath(constants.APIServerCertName)
	beforeLeaf, err := os.ReadFile(leafPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		done, err := p.Check(ctx, c)
		if err != nil || !done {
			t.Fatalf("round %d Check = (%v, %v), want (true, nil)", i, done, err)
		}
		if err := p.Run(ctx, c); err != nil {
			t.Fatalf("round %d Run: %v", i, err)
		}
	}
	if restarter.calls != 0 {
		t.Fatalf("叶子已到 CA 到期上限，连续 Run 不应重启组件: %v", restarter.components)
	}
	afterLeaf, err := os.ReadFile(leafPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterLeaf) != string(beforeLeaf) {
		t.Fatal("叶子已到 CA 到期上限，连续 Check/Run 不应重签或改动证书文件")
	}
}

// TestCAExpiryStillAllowsRenewalWhenExtendable 固定：只有“已到 CA 到期上限”
// 才是终态；CA 仍能把叶子延长到更晚时，进入续期窗口的叶子必须照常重签并重启。
func TestCAExpiryStillAllowsRenewalWhenExtendable(t *testing.T) {
	cluster, host := testCluster()
	cluster.ControlPlane.PKI.KeyAlgorithm = clusterconfig.KeyAlgorithmECDSAP256
	c := testContext(t, cluster, host)
	restarter := &recordingRestarter{}
	p := newTestPhase(caExpiryRestarter(restarter))
	ctx := context.Background()
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	restarter.calls, restarter.components = 0, nil

	targets, err := desiredTargets(c)
	if err != nil {
		t.Fatal(err)
	}
	var target desiredCert
	found := false
	for _, candidate := range targets {
		if candidate.leaf.ID == pki.CertAPIServer {
			target, found = candidate, true
			break
		}
	}
	if !found {
		t.Fatal("desiredTargets 缺少 apiserver 证书")
	}
	var certPath, keyPath string
	for _, pair := range caPairs(c) {
		if pair.ID == target.leaf.CA {
			certPath, keyPath = pair.Paths(c.Paths)
		}
	}
	if certPath == "" {
		t.Fatal("找不到 apiserver 证书对应的 CA")
	}
	ca, present, err := pki.LoadCAIfExists(certPath, keyPath)
	if err != nil || !present {
		t.Fatalf("load CA: present=%v err=%v", present, err)
	}
	// 用同一 CA、同一身份重签一张只剩 10 天（在 30 天窗口内、但 CA 还能把
	// 有效期延长到约一年）的叶子，模拟正常续期场景。
	cfg := target.cfg
	cfg.Validity = 10 * 24 * time.Hour
	issued, err := ca.Issue(cfg)
	if err != nil {
		t.Fatalf("issue short-lived leaf: %v", err)
	}
	leafPath, leafKeyPath := target.leaf.Paths(c.Paths)
	if err := pki.WriteCertAndKey(leafPath, leafKeyPath, issued.Cert, issued.Key); err != nil {
		t.Fatal(err)
	}
	old := parseCert(t, leafPath)

	done, err := p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("CA 仍可延长时，窗口内的叶子不能被 Check 判为已收敛")
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if restarter.calls == 0 || !slices.Contains(restarter.components, constants.ComponentAPIServer) {
		t.Fatalf("重签后应重启 apiserver，实际 restarter=%+v", restarter)
	}
	renewed := parseCert(t, leafPath)
	if !renewed.NotAfter.After(old.NotAfter) {
		t.Fatalf("续期后的 NotAfter %s 应晚于旧证书 %s", renewed.NotAfter, old.NotAfter)
	}
	if done, err := p.Check(ctx, c); err != nil || !done {
		t.Fatalf("续期后 Check = (%v, %v), want (true, nil)", done, err)
	}
}
