package bom

import (
	"strings"
	"testing"
)

func TestParseRelease(t *testing.T) {
	valid := []struct {
		raw        string
		canonical  string
		line       string
		kubernetes string
		patch      int
		revision   int
	}{
		{"v1.37.4-kp.1", "v1.37.4-kp.1.0", "v1.37.4-kp.1", "v1.37.4", 1, 0},
		{"v1.37.4-kp.1.0", "v1.37.4-kp.1.0", "v1.37.4-kp.1", "v1.37.4", 1, 0},
		{"v1.37.4-kp.1.2", "v1.37.4-kp.1.2", "v1.37.4-kp.1", "v1.37.4", 1, 2},
		{"v1.37.10-kp.2", "v1.37.10-kp.2.0", "v1.37.10-kp.2", "v1.37.10", 2, 0},
		{"v1.37.1", "v1.37.1", "v1.37.1", "v1.37.1", 0, 0},
		{"v1.37.1-alpha.1-kp.1", "v1.37.1-alpha.1-kp.1.0", "v1.37.1-alpha.1-kp.1", "v1.37.1-alpha.1", 1, 0},
	}
	for _, tc := range valid {
		r, err := ParseRelease(tc.raw)
		if err != nil {
			t.Fatalf("ParseRelease(%q): %v", tc.raw, err)
		}
		if r.Kubernetes != tc.kubernetes || r.Patch != tc.patch || r.Revision != tc.revision || r.String() != tc.canonical || r.MaterialLine() != tc.line {
			t.Fatalf("ParseRelease(%q) = %+v (String=%q, Line=%q), want kubernetes=%q patch=%d revision=%d",
				tc.raw, r, r.String(), r.MaterialLine(), tc.kubernetes, tc.patch, tc.revision)
		}
	}

	invalid := []string{
		"", "1.37.1", "v", "v1", "v1.", "v1..2", "v1.2.3.4", "v1.31",
		"v01.2.3", "v1.02.3", "v1.37.1-kp", "v1.37.1-kp.0",
		"v1.37.1-kp.1.2.3", "v1.37.1-alpha..1-kp.1",
		// kp.N 只接受不带前导零/符号的十进制正整数。
		"v1.37.1-kp.01", "v1.37.1-kp.+1", "v1.37.1-kp.1a", "v1.37.1-kp. ",
		// 数字段必须是纯数字。
		"v+1.2.3",
		// release 会进入物料目录名：prerelease/build 中的斜杠、空白都不是合法 SemVer。
		"v1.37.1+../../../../etc/systemd/system",
		"v1.37.1-kp.1/../../etc/systemd/system",
		"v1.37.1-alpha/../../etc-kp.1",
		"v1.37.1+build/../../etc",
		"v1.37.1+build with space",
		"v1.37.1+build..next",
		"v1.37.1+build+extra",
		"v1.37.1-alpha_beta",
		" v1.37.1-kp.1",
	}
	for _, raw := range invalid {
		if r, err := ParseRelease(raw); err == nil {
			t.Fatalf("ParseRelease(%q) succeeded: %+v", raw, r)
		}
	}
	// build metadata 被忽略（与 validateSemver 的注释一致）。
	if r, err := ParseRelease("v1.37.1+build.7-kp.2"); err != nil || r.Patch != 2 || !strings.HasPrefix(r.Kubernetes, "v1.37.1") {
		t.Fatalf("带 build metadata 的 release 应可解析: %+v, %v", r, err)
	}
}
