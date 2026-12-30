package material

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
)

func TestFingerprintStableAndOrderIndependent(t *testing.T) {
	b := bom.MustLoad().Clone()
	fp1, err := Fingerprint(b, "linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	// 同样的 BOM 再算一次必须一致。
	fp2, err := Fingerprint(b.Clone(), "linux", "amd64")
	if err != nil || fp1 != fp2 {
		t.Fatalf("fingerprint not stable: %s vs %s (%v)", fp1, fp2, err)
	}
	// 平台不同 → 指纹不同。
	if fpArm, _ := Fingerprint(b, "linux", "arm64"); fpArm == fp1 {
		t.Fatal("different arch must produce a different fingerprint")
	}
	// release（kp 号/修订号）不参与指纹。
	b2 := b.Clone()
	b2.Release = "v1.37.4-kp.9.7"
	if fp3, _ := Fingerprint(b2, "linux", "amd64"); fp3 != fp1 {
		t.Fatal("release must not affect the material fingerprint")
	}
	// 组件版本变化 → 指纹变化。
	b3 := b.Clone()
	c := b3.Components["coredns"]
	c.Version = "v9.9.9"
	b3.Components["coredns"] = c
	if fp4, _ := Fingerprint(b3, "linux", "amd64"); fp4 == fp1 {
		t.Fatal("component version change must change the fingerprint")
	}
	if _, err := Fingerprint(nil, "linux", "amd64"); err == nil {
		t.Fatal("nil BOM must fail")
	}
	if _, err := Fingerprint(b, "", "amd64"); err == nil {
		t.Fatal("empty platform must fail")
	}
}

func TestKeyDefaultAndSite(t *testing.T) {
	def := bom.MustLoad()
	key, err := Key(def, "linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := bom.ParseRelease(def.Release)
	if key != rel.MaterialLine() {
		t.Fatalf("default material key = %s, want material line %s", key, rel.MaterialLine())
	}
	if err := ValidateKey(key); err != nil {
		t.Fatalf("default key must validate: %v", err)
	}

	// 同一物料线的另一个修订（只有 kp.N.M 的 M 变化）仍是同一份默认物料。
	rev := def.Clone()
	rev.Release = rel.Kubernetes + "-kp." + itoa(rel.Patch) + "." + itoa(rel.Revision+1)
	if k2, _ := Key(rev, "linux", "amd64"); k2 != key {
		t.Fatalf("revision bump changed the default material key: %s vs %s", k2, key)
	}

	// 默认 BOM 升到新的物料线（N 递增）→ 官方物料 key 也随之变成新物料线。
	nextLine := def.Clone()
	nextLine.Release = rel.Kubernetes + "-kp." + itoa(rel.Patch+1) + ".0"
	if k3, _ := Key(nextLine, "linux", "amd64"); k3 != rel.Kubernetes+"-kp."+itoa(rel.Patch+1) {
		t.Fatalf("default material key should follow the default BOM's material line, got %s", k3)
	}

	// 站点物料：覆盖了组件版本。
	site, _, err := def.WithVersionOverrides(map[string]string{"coredns": "v1.12.9"})
	if err != nil {
		t.Fatal(err)
	}
	siteKey, err := Key(site, "linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if siteKey == key {
		t.Fatal("site material must not share the default key")
	}
	if !strings.HasPrefix(siteKey, def.Kubernetes+"-x-") {
		t.Fatalf("site key %s must be <k8s>-x-<hash>", siteKey)
	}
	if err := ValidateKey(siteKey); err != nil {
		t.Fatalf("site key must validate: %v", err)
	}
	// 跨架构站点物料 key 不同。
	if other, _ := Key(site, "linux", "arm64"); other == siteKey {
		t.Fatal("site material key must include the platform")
	}
	// 相同生效 BOM 在另一“版本”的 kphase 下（release 不同）算出同一个 key：
	// 站点物料是内容寻址的，不绑定 kphase 版本。
	site2 := site.Clone()
	site2.Release = "v1.37.4-kp.7.3"
	if k, _ := Key(site2, "linux", "amd64"); k != siteKey {
		t.Fatalf("site material key must not depend on release: %s vs %s", k, siteKey)
	}

	// 覆盖 kubernetesVersion 的站点物料前缀是生效的 k8s 版本，不带 kp。
	// （用整组固定接口构造）
	names := make([]string, 0)
	for name, c := range def.Components {
		if c.Category == bom.CategoryK8s || strings.HasPrefix(name, "kube") {
			names = append(names, name)
		}
	}
	// 这里不依赖完整的 k8s 组：只要验证 SiteKey 前缀规则。
	if got := SiteKey("v1.37.5", strings.Repeat("a", 64)); got != "v1.37.5-x-"+strings.Repeat("a", 12) {
		t.Fatalf("SiteKey = %s", got)
	}
	if got := SiteKey("v1.37.5", "short"); got != "v1.37.5-x-short" {
		t.Fatalf("SiteKey short = %s", got)
	}
}

func TestValidateKeyRejectsBadValues(t *testing.T) {
	bad := []string{
		"", "v1.37.4-kp.1.0", "v1.37.4-kp.1.2", "v1.37.4-kp.0", "v1.37.4-kp.01",
		"v1.37.4-x-abc", "v1.37.4-x-" + strings.Repeat("g", 12),
		"v1.37.4-kp.1/../../etc", "../v1.37.4-kp.1", "v1.37.4 kp.1", "v1.37.4-kp.1 ",
	}
	for _, k := range bad {
		if err := ValidateKey(k); err == nil {
			t.Errorf("ValidateKey(%q) succeeded, want error", k)
		}
	}
	good := []string{"v1.37.4-kp.1", "v1.37.4-x-0123456789ab"}
	for _, k := range good {
		if err := ValidateKey(k); err != nil {
			t.Errorf("ValidateKey(%q): %v", k, err)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
