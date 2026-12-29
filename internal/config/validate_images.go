package config

import (
	"regexp"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

// kubernetesVersionPattern 限定 kubernetesVersion 的形状：vX.Y.Z，不接受
// 预发布后缀（kphase 只发稳定版）。
var kubernetesVersionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// validateVersionOverride 校验单个组件的版本覆盖。空串表示使用 BOM 默认
// 版本；全空白同样视为"写了但没写对"，必须报错而不是悄悄回退到默认。
func validateVersionOverride(res *ValidationResult, p *field.Path, value string) {
	if value == "" {
		return
	}
	if strings.TrimSpace(value) == "" {
		res.Errors = append(res.Errors, field.Required(p, "component version must not be empty"))
	}
}

// validateImageReference 校验单个组件的完整镜像引用覆盖。空串表示使用 BOM
// 默认镜像。
func validateImageReference(res *ValidationResult, p *field.Path, ref string) {
	if ref == "" {
		return
	}
	if strings.TrimSpace(ref) == "" {
		res.Errors = append(res.Errors, field.Required(p, "image must not be empty"))
		return
	}
	if ref != strings.TrimSpace(ref) {
		res.Errors = append(res.Errors, field.Invalid(p, ref, "image must not contain surrounding whitespace"))
		return
	}
	if strings.ContainsFunc(ref, unicode.IsSpace) {
		res.Errors = append(res.Errors, field.Invalid(p, ref, "image must not contain whitespace"))
		return
	}
	if !strings.Contains(ref, "/") {
		res.Errors = append(res.Errors, field.Invalid(p, ref, "image must be a full reference including registry host"))
		return
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	if !strings.ContainsAny(last, ":@") {
		res.Errors = append(res.Errors, field.Invalid(p, ref, "image must include a tag or digest"))
	}
}

// validateKubernetesVersion 校验 k8s 版本入口的形状。
// 版本范围/整组规则由加载阶段的 bom.WithVersionOverrides 负责；
// 这里只做不依赖 BOM 的格式校验。
func validateKubernetesVersion(res *ValidationResult, c *Cluster, p *field.Path) {
	raw := strings.TrimSpace(c.KubernetesVersion)
	if raw == "" {
		return
	}
	// 前导 v 可写可不写；真实生效值与 BOM 一样使用 v 前缀。
	if !kubernetesVersionPattern.MatchString("v" + versionInputBody(raw)) {
		res.Errors = append(res.Errors, field.Invalid(p, c.KubernetesVersion,
			"must be a Kubernetes version like v1.31.0 (leading v is optional)"))
	}
}
