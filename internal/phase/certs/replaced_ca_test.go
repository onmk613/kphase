package certs

import (
	"context"
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/pki"
)

// TestReplacedCATriggersReissue 固定 P0：CA 私钥被替换（join --replace-pki 之类）
// 之后，旧 CA 签发的叶子证书即使 SAN 一致也必须重签，并重启组件。
func TestReplacedCATriggersReissue(t *testing.T) {
	cluster, host := testCluster()
	c := testContext(t, cluster, host)
	restarter := &recordingRestarter{}
	p := newTestPhase(func(_ context.Context, _ *phase.Context, components map[string]bool) error {
		return restarter.Restart(context.Background(), sortedNames(components))
	})
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	restarter.components = nil
	before := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))

	// 换掉 kubernetes-ca（保留 front-proxy-ca / etcd-ca 不变）。
	replacement, err := pki.NewCA("kubernetes-ca", pki.RSA2048, constants.DefaultCATTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.WriteToDisk(c.Paths.CertPath(constants.CACertName), c.Paths.CertPath(constants.CAKeyName)); err != nil {
		t.Fatal(err)
	}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("CA 被替换后 Check 必须为 false（旧叶子证书不是当前 CA 签发的）")
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run after CA replacement: %v", err)
	}
	after := parseCert(t, c.Paths.CertPath(constants.APIServerCertName))
	if string(before.Raw) == string(after.Raw) {
		t.Fatal("CA 被替换后 apiserver 证书必须重签")
	}
	if err := after.CheckSignatureFrom(replacement.Cert); err != nil {
		t.Fatalf("新证书不是由新 CA 签发的: %v", err)
	}
	if !slices.Contains(restarter.components, constants.ComponentAPIServer) {
		t.Fatalf("重签后必须重启 apiserver，实际 %v", restarter.components)
	}
	if done, err := p.Check(context.Background(), c); err != nil || !done {
		t.Fatalf("重签后 Check = (%v,%v)，期望 (true,nil)", done, err)
	}
}
