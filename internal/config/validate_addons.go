package config

import (
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

func validateAddons(res *ValidationResult, c *Cluster, spec *field.Path) {
	if r := c.Addons.CoreDNS.Replicas; r != nil && *r < 0 {
		res.Errors = append(res.Errors, field.Invalid(spec.Child("coredns", "replicas"), *r, "must not be negative"))
	}
	// upstream/hosts 的每一项都会逐行写进 Corefile 的受管区块：空白条目、换行
	// 或 Corefile 的结构字符（"{"、"}"、"# 注释"）会让区块解析失败，CoreDNS
	// 起不来；错误要到 addon phase 等待 Pod 就绪时才暴露。
	p := spec.Child("coredns")
	validateVersionOverride(res, p.Child("version"), c.Addons.CoreDNS.Version)
	validateImageReference(res, p.Child("image"), c.Addons.CoreDNS.Image)
	for i, entry := range c.Addons.CoreDNS.Upstream {
		// upstream 是单个 forward 目标（文件路径或 IP[:port]），多项之间由
		// 渲染时用空格连接，条目内部不能再有空白。
		validateCoreDNSEntry(res, p.Child("upstream").Index(i), entry, true)
	}
	for i, entry := range c.Addons.CoreDNS.Hosts {
		// hosts 条目形如 "IP host [alias...]"，字段之间恰好用单个空格分隔。
		validateCoreDNSEntry(res, p.Child("hosts").Index(i), entry, false)
	}
}

// validateCoreDNSEntry 校验一个写进 Corefile 的条目。singleToken 为 true 时
// 条目内部不允许出现任何空白。
func validateCoreDNSEntry(res *ValidationResult, p *field.Path, entry string, singleToken bool) {
	if strings.TrimSpace(entry) == "" {
		res.Errors = append(res.Errors, field.Invalid(p, entry, "must not be empty"))
		return
	}
	if strings.TrimSpace(entry) != entry {
		res.Errors = append(res.Errors, field.Invalid(p, entry, "must not contain surrounding whitespace"))
	}
	if strings.ContainsAny(entry, "\t\n\r") {
		res.Errors = append(res.Errors, field.Invalid(p, entry, "must not contain tabs or newlines"))
	}
	if strings.ContainsAny(entry, "{}#") {
		res.Errors = append(res.Errors, field.Invalid(p, entry, "must not contain Corefile syntax characters '{', '}' or '#'"))
	}
	if singleToken && strings.ContainsAny(entry, " ") {
		res.Errors = append(res.Errors, field.Invalid(p, entry, "must be a single path or resolver address without spaces"))
	}
}
