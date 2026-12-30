package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/yaml"
)

// validateAuditSpec 校验与文件内容无关的审计配置规则：开关、策略与策略文件
// 的互斥、路径格式与内联策略正文。普通 Validate 与 EffectivePolicy 共用它，
// 保证两处接受的配置完全一致。
func validateAuditSpec(a AuditSpec, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	policySet := strings.TrimSpace(a.Policy) != ""
	// policyFile 按原值判断是否设置：全空白路径也要报错，不能当作"未设置"
	// 而静默回退到内置策略。
	policyFileSet := a.PolicyFile != ""
	if !a.IsEnabled() {
		if policySet {
			errs = append(errs, field.Forbidden(p.Child("policy"), "audit policy requires controlPlane.audit.enabled=true"))
		}
		if policyFileSet {
			errs = append(errs, field.Forbidden(p.Child("policyFile"), "audit policy requires controlPlane.audit.enabled=true"))
		}
		return errs
	}
	if policySet && policyFileSet {
		return append(errs, field.Invalid(p.Child("policyFile"), a.PolicyFile,
			"policy and policyFile are mutually exclusive; set only one"))
	}
	if policyFileSet {
		if err := validateAuditPolicyPath(a.PolicyFile); err != nil {
			errs = append(errs, field.Invalid(p.Child("policyFile"), a.PolicyFile, err.Error()))
		}
		return errs
	}
	if policySet {
		errs = append(errs, auditPolicyErrors(a.Policy, p.Child("policy"))...)
	}
	return errs
}

// EffectivePolicy 返回实际生效的审计策略内容。
//
// policyFile 是 master 本机上的文件，不在普通配置解析/校验阶段读取：
// worker join、status、bundle pack 都会解析同一份 cluster.yaml，不能因为
// 本机没有那份 master 文件而失败。需要实际生效内容的渲染与摘要路径必须
// 调用这个方法并在文件缺失、为空或格式非法时失败，绝不能退回内置策略。
func (s AuditSpec) EffectivePolicy() (string, error) {
	p := field.NewPath("controlPlane", "audit")
	if errs := validateAuditSpec(s, p); len(errs) > 0 {
		return "", errs.ToAggregate()
	}
	if !s.IsEnabled() {
		return "", nil
	}
	if s.PolicyFile != "" {
		path := p.Child("policyFile")
		data, err := os.ReadFile(s.PolicyFile)
		if err != nil {
			return "", field.Invalid(path, s.PolicyFile, fmt.Sprintf("cannot read audit policy file: %v", err))
		}
		if strings.TrimSpace(string(data)) == "" {
			return "", field.Invalid(path, s.PolicyFile, "audit policy file is empty")
		}
		if errs := auditPolicyErrors(string(data), path); len(errs) > 0 {
			return "", errs.ToAggregate()
		}
		return string(data), nil
	}
	if strings.TrimSpace(s.Policy) != "" {
		return s.Policy, nil
	}
	return "", nil
}

// validateAuditPolicyPath 做不依赖本机文件内容的路径校验，供普通配置校验与
// EffectivePolicy 共用。
func validateAuditPolicyPath(path string) error {
	if strings.ContainsFunc(path, unicode.IsSpace) {
		return fmt.Errorf("must not contain whitespace")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("must be an absolute path")
	}
	return nil
}

// auditPolicyErrors 校验审计策略正文，返回带字段路径的错误。内联 policy 与
// policyFile 内容共用这一份规则，避免两条路径的接受范围漂移。
func auditPolicyErrors(text string, p *field.Path) field.ErrorList {
	var doc struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Rules      []struct {
			Level string `yaml:"level"`
		} `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return field.ErrorList{field.Invalid(p, "invalid YAML", err.Error())}
	}
	var errs field.ErrorList
	if doc.APIVersion != "audit.k8s.io/v1" {
		errs = append(errs, field.Invalid(p.Child("apiVersion"), doc.APIVersion, "must be audit.k8s.io/v1"))
	}
	if doc.Kind != "Policy" {
		errs = append(errs, field.Invalid(p.Child("kind"), doc.Kind, "must be Policy"))
	}
	if len(doc.Rules) == 0 {
		errs = append(errs, field.Required(p.Child("rules"), "at least one audit rule is required"))
	}
	for i, rule := range doc.Rules {
		switch rule.Level {
		case "None", "Metadata", "Request", "RequestResponse":
		default:
			errs = append(errs, field.NotSupported(p.Child("rules").Index(i).Child("level"), rule.Level,
				[]string{"None", "Metadata", "Request", "RequestResponse"}))
		}
	}
	return errs
}
