package config

import (
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/jsonx"
)

// TestDurationSupportsDayAndWeekUnits 覆盖 cluster.yaml 中使用的单位
// （certValidity: 87600h、warnBefore: 30d、备份间隔 6h）。
func TestDurationSupportsDayAndWeekUnits(t *testing.T) {
	cases := map[string]time.Duration{
		"30s":    30 * time.Second,
		"30m":    30 * time.Minute,
		"6h":     6 * time.Hour,
		"30d":    30 * 24 * time.Hour,
		"2w":     14 * 24 * time.Hour,
		"87600h": 87600 * time.Hour,
		"1.5d":   36 * time.Hour,
	}
	for in, want := range cases {
		var d Duration
		if err := jsonx.Unmarshal([]byte(`"`+in+`"`), &d); err != nil {
			t.Fatalf("unmarshal %q: %v", in, err)
		}
		if d.D() != want {
			t.Errorf("%q parsed as %s, want %s", in, d.D(), want)
		}
	}
	for _, bad := range []string{"", "abc", "10x", "-"} {
		var d Duration
		if err := jsonx.Unmarshal([]byte(`"`+bad+`"`), &d); err == nil && bad != "" {
			t.Errorf("unmarshal %q must fail", bad)
		}
	}
}

// TestDurationRejectsBareNumbers 裸数字不再被当作纳秒接受：配置里只能写带单位
// 的字符串。曾经 `caValidity: 87600` 会被解析成 87600 纳秒的有效期。
func TestDurationRejectsBareNumbers(t *testing.T) {
	for _, raw := range []string{`87600`, `0`, `1.5`, `true`} {
		var d Duration
		if err := jsonx.Unmarshal([]byte(raw), &d); err == nil {
			t.Errorf("unmarshal %s must fail, got %s", raw, d)
		}
	}
	// 经过 YAML 加载的整数字段同样被拒绝（sigs.k8s.io/yaml 走 JSON）。
	var pki PKISpec
	if err := yaml.UnmarshalStrict([]byte("caValidity: 87600\n"), &pki); err == nil {
		t.Fatal("caValidity: 87600（裸数字）必须被拒绝")
	}
}

// TestValidatePKIDurationMinimum 守住 ≥ 1h 的下限：手滑写成 30m 或把 h 写成 m
// 会得到一张续期窗口还没到就过期的证书。
func TestValidatePKIDurationMinimum(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.PKI.CertValidity = Duration(30 * time.Minute)
	if res := Validate(c); res.OK() {
		t.Fatal("certValidity=30m 应被拒绝（必须 ≥ 1h）")
	}
	c = DefaultCluster()
	c.ControlPlane.PKI.CAValidity = Duration(1 * time.Hour)
	c.ControlPlane.PKI.CertValidity = Duration(1 * time.Hour)
	if res := Validate(c); !res.OK() {
		t.Fatalf("caValidity/certValidity=1h 应通过: %v", res.Err())
	}
}

// TestDurationMarshalsAsString 让配置保持人类可编辑。
func TestDurationMarshalsAsString(t *testing.T) {
	d := Duration(90 * time.Minute)
	data, err := jsonx.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `"1h30m0s"` {
		t.Fatalf("marshalled as %s", data)
	}
}
