package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/onmk613/kphase/internal/safepath"
)

// ValidationResult 承载错误与非致命警告。
type ValidationResult struct {
	Errors   field.ErrorList
	Warnings []string
	// Advisories 是不改变本次命令结果的静态拓扑提示（例如 local-proxy 的
	// master 变更耦合）。它们只在显式 `config validate` 时展示；普通
	// init/join/repair 每次加载配置都重复打印同一句话只会造成噪声。
	Advisories []string
}

// OK 报告校验是否通过。
func (r ValidationResult) OK() bool { return len(r.Errors) == 0 }

// Err 返回聚合错误，校验通过时返回 nil。
func (r ValidationResult) Err() error {
	if r.OK() {
		return nil
	}
	return r.Errors.ToAggregate()
}

func (r *ValidationResult) warnf(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func (r *ValidationResult) advisoryf(format string, args ...any) {
	r.Advisories = append(r.Advisories, fmt.Sprintf(format, args...))
}

// Validate 按文档规则校验集群配置。调用方应先执行 SetDefaults。
func Validate(c *Cluster) ValidationResult {
	var res ValidationResult
	if c == nil {
		res.Errors = append(res.Errors, field.Required(field.NewPath(""), "cluster configuration is empty"))
		return res
	}
	clusterPath := field.NewPath("cluster")
	controlPlanePath := field.NewPath("controlPlane")
	nodePath := field.NewPath("node")

	validateKubernetesVersion(&res, c, field.NewPath("kubernetesVersion"))
	validateHosts(&res, c, clusterPath)
	validatePKI(&res, c, controlPlanePath)
	validateRuntime(&res, c, nodePath)
	validateComponentVersions(&res, c, field.NewPath("images"))
	validateImageOverrides(&res, c, field.NewPath("images"))
	validateEtcd(&res, c, controlPlanePath)
	validateNetwork(&res, c, field.NewPath("network"))
	validateKubelet(&res, c, nodePath)
	validateAddons(&res, c, field.NewPath("addons"))
	validateHostInit(&res, c, nodePath)
	validateControlPlane(&res, c, controlPlanePath)
	validateAudit(&res, c)
	validateExtraArgs(&res, c)
	return res
}

func validateEnum(res *ValidationResult, path *field.Path, value string, allowed []string) {
	if slices.Contains(allowed, value) {
		return
	}
	res.Errors = append(res.Errors, field.NotSupported(path, value, allowed))
}

// validateDataDir 要求数据目录是 kphase 可以整体删除的绝对路径。
// 规则交给 safepath.AssertRemovable——reset/purge 真正执行 RemoveAll 前的同一道
// 守卫：拒绝 ".."、非规范形式（"."、重复分隔符、尾部 "/"）、系统目录与层数过浅
// 的路径。校验放过而 reset 拒绝，用户要到重置节点时才发现问题；两边用同一个
// 函数，"validate 通过"就意味着"reset 能执行"。
func validateDataDir(res *ValidationResult, p *field.Path, value string) {
	if value == "" {
		return
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		res.Errors = append(res.Errors, field.Invalid(p, value, "must not contain whitespace"))
		return
	}
	if !filepath.IsAbs(value) {
		res.Errors = append(res.Errors, field.Invalid(p, value, "must be an absolute path"))
		return
	}
	if err := safepath.AssertRemovable(value); err != nil {
		res.Errors = append(res.Errors, field.Invalid(p, value, err.Error()))
	}
}
