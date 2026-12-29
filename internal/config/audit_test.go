package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validAuditPolicyYAML = `apiVersion: audit.k8s.io/v1
kind: Policy
rules:
  - level: Metadata
`

func writeAuditPolicyFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit-policy.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAuditDefaults(t *testing.T) {
	c := DefaultCluster()
	a := c.ControlPlane.Audit
	if !a.IsEnabled() || a.MaxAge() != 7 || a.MaxBackup() != 10 || a.MaxSize() != 100 {
		t.Fatalf("audit 默认值不正确: %+v", a)
	}
	if a.Policy != "" {
		t.Fatalf("默认 policy 应为空（使用内置策略），got %q", a.Policy)
	}
}

func TestAuditPolicyValidation(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.Audit.Policy = `apiVersion: audit.k8s.io/v1
kind: Policy
rules:
  - level: Metadata
`
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法审计策略被拒绝: %v", res.Errors)
	}

	bad := []struct {
		name   string
		policy string
	}{
		{"yaml", "not: [valid"},
		{"apiVersion", "apiVersion: v1\nkind: Policy\nrules:\n  - level: Metadata\n"},
		{"kind", "apiVersion: audit.k8s.io/v1\nkind: Config\nrules:\n  - level: Metadata\n"},
		{"rules", "apiVersion: audit.k8s.io/v1\nkind: Policy\n"},
		{"level", "apiVersion: audit.k8s.io/v1\nkind: Policy\nrules:\n  - level: Everything\n"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultCluster()
			c.ControlPlane.Audit.Policy = tc.policy
			if res := Validate(c); res.OK() {
				t.Fatal("非法审计策略应被拒绝")
			}
		})
	}
}

func TestAuditDisabledRejectsPolicy(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.Audit.Enabled = new(false)
	c.ControlPlane.Audit.Policy = "apiVersion: audit.k8s.io/v1\nkind: Policy\nrules:\n  - level: Metadata\n"
	res := Validate(c)
	if res.OK() {
		t.Fatal("关闭 audit 时不应接受 policy")
	}
	if !strings.Contains(res.Errors.ToAggregate().Error(), "policy") {
		t.Fatalf("错误应指向 policy: %v", res.Errors)
	}
}

func TestAuditReservedExtraArgs(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.APIServer.ExtraArgs = map[string]string{"audit-log-maxage": "14"}
	res := Validate(c)
	if res.OK() {
		t.Fatal("audit-log-maxage 不应允许写在 apiServer.extraArgs")
	}
	if !strings.Contains(res.Errors.ToAggregate().Error(), "controlPlane.audit") {
		t.Fatalf("错误应指向 controlPlane.audit: %v", res.Errors)
	}
}

func TestAuditPolicyFileValidation(t *testing.T) {
	path := writeAuditPolicyFile(t, validAuditPolicyYAML)
	c := DefaultCluster()
	c.ControlPlane.Audit.PolicyFile = path
	if res := Validate(c); !res.OK() {
		t.Fatalf("合法审计策略文件被拒绝: %v", res.Errors)
	}
	got, err := c.ControlPlane.Audit.EffectivePolicy()
	if err != nil {
		t.Fatalf("读取有效审计策略: %v", err)
	}
	if got != validAuditPolicyYAML {
		t.Fatalf("有效策略应来自文件内容，got %q", got)
	}
}

func TestAuditPolicyFileRejectsBadContent(t *testing.T) {
	path := writeAuditPolicyFile(t, "apiVersion: audit.k8s.io/v1\nkind: Policy\nrules:\n  - level: Everything\n")
	c := DefaultCluster()
	c.ControlPlane.Audit.PolicyFile = path
	// 普通 Validate 不读取 master 本机文件，因此这里必须通过；实际使用策略
	// 内容的 EffectivePolicy 必须拒绝。
	if res := Validate(c); !res.OK() {
		t.Fatalf("普通配置校验不应读取 policyFile 内容: %v", res.Errors)
	}
	if _, err := c.ControlPlane.Audit.EffectivePolicy(); err == nil || !strings.Contains(err.Error(), "policyFile") {
		t.Fatalf("文件中的非法审计策略应被 EffectivePolicy 拒绝: %v", err)
	}
}

func TestAuditPolicyFileErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	empty := writeAuditPolicyFile(t, " \n")
	cases := []struct {
		name string
		path string
		want string
		// validateFails 表示结构校验本身失败（相对路径）；其余情况是
		// 文件正文问题，普通 Validate 允许，EffectivePolicy 必须失败。
		validateFails bool
	}{
		{"missing", missing, "cannot read audit policy file", false},
		{"empty", empty, "audit policy file is empty", false},
		{"directory", t.TempDir(), "cannot read audit policy file", false},
		{"relative", "audit-policy.yaml", "must be an absolute path", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultCluster()
			c.ControlPlane.Audit.PolicyFile = tc.path
			res := Validate(c)
			if tc.validateFails {
				if res.OK() || !strings.Contains(res.Errors.ToAggregate().Error(), tc.want) {
					t.Fatalf("policyFile=%q 应结构校验失败: %v", tc.path, res.Errors)
				}
				return
			}
			if !res.OK() {
				t.Fatalf("policyFile=%q 的结构校验不应读取文件内容: %v", tc.path, res.Errors)
			}
			if _, err := c.ControlPlane.Audit.EffectivePolicy(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应包含 %q，实际: %v", tc.want, err)
			}
		})
	}
}

func TestAuditPolicyAndPolicyFileAreMutuallyExclusive(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.Audit.Policy = validAuditPolicyYAML
	c.ControlPlane.Audit.PolicyFile = writeAuditPolicyFile(t, validAuditPolicyYAML)
	res := Validate(c)
	if res.OK() {
		t.Fatal("同时设置 policy 与 policyFile 应被拒绝")
	}
	if !strings.Contains(res.Errors.ToAggregate().Error(), "mutually exclusive") {
		t.Fatalf("错误应说明二者互斥: %v", res.Errors)
	}
}

func TestAuditDisabledRejectsPolicyFile(t *testing.T) {
	c := DefaultCluster()
	c.ControlPlane.Audit.Enabled = new(false)
	c.ControlPlane.Audit.PolicyFile = writeAuditPolicyFile(t, validAuditPolicyYAML)
	res := Validate(c)
	if res.OK() || !strings.Contains(res.Errors.ToAggregate().Error(), "policyFile") {
		t.Fatalf("关闭 audit 时不应接受 policyFile: %v", res.Errors)
	}
}

func TestLoadClusterReadsAuditPolicyFile(t *testing.T) {
	path := writeAuditPolicyFile(t, validAuditPolicyYAML)
	doc := fmt.Sprintf(`cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [master]}
controlPlane:
  audit:
    policyFile: %q
`, path)
	c, err := LoadCluster([]byte(doc))
	if err != nil {
		t.Fatalf("LoadCluster: %v", err)
	}
	got, err := c.ControlPlane.Audit.EffectivePolicy()
	if err != nil {
		t.Fatalf("LoadCluster 后读取有效策略: %v", err)
	}
	if got != validAuditPolicyYAML {
		t.Fatalf("LoadCluster 应把文件内容读入有效策略，got %q", got)
	}
}

func TestLoadClusterDoesNotRequireMasterLocalPolicyFile(t *testing.T) {
	doc := fmt.Sprintf(`cluster:
  hosts:
    - {name: m1, address: 10.0.0.1, roles: [master]}
    - {name: w1, address: 10.0.0.2, roles: [worker]}
controlPlane:
  endpoint: https://10.0.0.1:6443
  audit:
    policyFile: %q
`, filepath.Join(t.TempDir(), "only-on-master.yaml"))
	c, err := LoadCluster([]byte(doc))
	if err != nil {
		t.Fatalf("worker/打包机解析 cluster.yaml 不应要求 master 本机策略文件: %v", err)
	}
	if _, err := c.ControlPlane.Audit.EffectivePolicy(); err == nil {
		t.Fatal("真正需要生效内容的路径仍必须在文件缺失时报错")
	}
}

func TestAuditPolicyFileDigestUsesEffectiveContent(t *testing.T) {
	inline := DefaultCluster()
	inline.ControlPlane.Audit.Policy = validAuditPolicyYAML
	inlineDigest, err := MasterConfigDigest(inline)
	if err != nil {
		t.Fatal(err)
	}

	path := writeAuditPolicyFile(t, validAuditPolicyYAML)
	byFile := DefaultCluster()
	byFile.ControlPlane.Audit.PolicyFile = path
	fileDigest, err := MasterConfigDigest(byFile)
	if err != nil {
		t.Fatal(err)
	}
	if fileDigest != inlineDigest {
		t.Fatalf("相同策略内容的内联与文件写法应得到相同摘要:\ninline=%s\nfile=%s", inlineDigest, fileDigest)
	}

	otherPath := writeAuditPolicyFile(t, validAuditPolicyYAML)
	byOtherPath := DefaultCluster()
	byOtherPath.ControlPlane.Audit.PolicyFile = otherPath
	if got, err := MasterConfigDigest(byOtherPath); err != nil || got != inlineDigest {
		t.Fatalf("只改文件路径不应改变摘要: digest=%s err=%v", got, err)
	}

	if err := os.WriteFile(path, []byte(`apiVersion: audit.k8s.io/v1
kind: Policy
rules:
  - level: None
`), 0o600); err != nil {
		t.Fatal(err)
	}
	changedDigest, err := MasterConfigDigest(byFile)
	if err != nil {
		t.Fatal(err)
	}
	if changedDigest == inlineDigest {
		t.Fatal("文件内容变化后配置摘要应变化")
	}
}
