package config

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/validate/content"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func validateHosts(res *ValidationResult, c *Cluster, spec *field.Path) {
	hostsPath := spec.Child("hosts")
	list := c.Cluster.Hosts
	if len(list) == 0 {
		res.Errors = append(res.Errors, field.Required(hostsPath, "at least one host is required"))
		return
	}

	names := map[string]int{}
	nodeNames := map[string]int{}
	addresses := map[string]string{}
	masters := 0
	for i, h := range list {
		hp := hostsPath.Index(i)
		validateHostName(res, h, hp, names, i)
		validateHostNodeName(res, h, hp, nodeNames, i)
		validateHostRoles(res, h, hp)
		validateHostAddresses(res, h, hp, addresses)
		validateHostLabels(res, h, hp)
		validateHostTaints(res, h, hp)
		if h.IsMaster() {
			masters++
		}
	}

	if masters == 0 {
		res.Errors = append(res.Errors, field.Required(hostsPath, "at least one host must have the master role"))
	}
	if masters%2 == 0 && !c.ControlPlane.Etcd.IsExternal() && masters > 0 {
		res.warnf("local etcd with %d masters: an even number of etcd members reduces fault tolerance", masters)
	}
}

func validateHostName(res *ValidationResult, h Host, hp *field.Path, names map[string]int, i int) {
	if h.Name == "" {
		res.Errors = append(res.Errors, field.Required(hp.Child("name"), "host name is required"))
		return
	}
	if errs := utilvalidation.IsDNS1123Subdomain(h.Name); len(errs) > 0 {
		res.Errors = append(res.Errors, field.Invalid(hp.Child("name"), h.Name, strings.Join(errs, "; ")))
		return
	}
	if prev, dup := names[h.Name]; dup {
		res.Errors = append(res.Errors, field.Duplicate(hp.Child("name"), fmt.Sprintf("%s (also hosts[%d])", h.Name, prev)))
		return
	}
	names[h.Name] = i
}

func validateHostNodeName(res *ValidationResult, h Host, hp *field.Path, nodeNames map[string]int, i int) {
	// nodeName 是 kubelet/etcd 的实际节点名和证书 CN；hostname 策略依赖远端主机，
	// 配置校验时只校验显式值并检查唯一性。
	source := h.NodeNameSource()
	if source == NodeNameFromHostname {
		return
	}
	if source == NodeNameFromAddress {
		if strings.TrimSpace(h.Address) == "" {
			res.Errors = append(res.Errors, field.Required(hp.Child("address"), "address is required when nodeName is address"))
		} else if addr, err := netip.ParseAddr(strings.TrimSpace(h.Address)); err == nil && addr.Is6() {
			res.Errors = append(res.Errors, field.Invalid(hp.Child("nodeName"), h.Address, "IPv6 address cannot be used as a Kubernetes NodeName"))
		}
	} else if addr, err := netip.ParseAddr(source); err == nil {
		if addr.Is6() {
			res.Errors = append(res.Errors, field.Invalid(hp.Child("nodeName"), source, "IPv6 address cannot be used as a Kubernetes NodeName"))
		}
	} else if errs := utilvalidation.IsDNS1123Subdomain(source); len(errs) > 0 {
		res.Errors = append(res.Errors, field.Invalid(hp.Child("nodeName"), source, strings.Join(errs, "; ")))
	}
	if effective := h.NodeNameOrName(); effective != "" {
		if prev, dup := nodeNames[effective]; dup {
			res.Errors = append(res.Errors, field.Duplicate(hp.Child("nodeName"), fmt.Sprintf("%s (also hosts[%d])", effective, prev)))
		} else {
			nodeNames[effective] = i
		}
	}
}

func validateHostRoles(res *ValidationResult, h Host, hp *field.Path) {
	if len(h.Roles) == 0 {
		res.Errors = append(res.Errors, field.Required(hp.Child("roles"), "at least one role is required"))
		return
	}
	seen := map[Role]bool{}
	for j, r := range h.Roles {
		if !r.Valid() {
			res.Errors = append(res.Errors, field.NotSupported(hp.Child("roles").Index(j), r, roleStrings()))
		}
		if seen[r] {
			res.Errors = append(res.Errors, field.Duplicate(hp.Child("roles").Index(j), r))
		}
		seen[r] = true
	}
}

// validateHostAddresses 校验 address 与 matchAddresses 的每一项，并做集群内去重。
// address 与 matchAddresses 分开遍历：AllAddresses 会跳过空 address，让
// matchAddresses[0] 被误报成 address。
func validateHostAddresses(res *ValidationResult, h Host, hp *field.Path, addresses map[string]string) {
	if h.Address == "" {
		res.Errors = append(res.Errors, field.Required(hp.Child("address"), "host address is required"))
	} else {
		validateHostAddress(res, hp.Child("address"), h.Address, addresses, h.Name)
	}
	for j, addr := range h.MatchAddresses {
		validateHostAddress(res, hp.Child("matchAddresses").Index(j), addr, addresses, h.Name)
	}
}

// validateHostAddress 拒绝不可用作节点地址的取值：未指定地址（0.0.0.0/::）、
// 回环与组播。它们能通过 netip.ParseAddr，却不能作为 kubelet/etcd/apiserver
// 的身份地址；一旦进入证书 SAN 与 etcd peer URL，要等组件起不来才会暴露。
func validateHostAddress(res *ValidationResult, ap *field.Path, addr string, addresses map[string]string, host string) {
	parsed, err := netip.ParseAddr(addr)
	if err != nil {
		res.Errors = append(res.Errors, field.Invalid(ap, addr, "not a valid IP address"))
		return
	}
	if parsed.Is6() {
		res.Errors = append(res.Errors, field.Invalid(ap, addr,
			"IPv6 is not supported yet: node addresses, CNI dual-stack and etcd URLs are IPv4-only"))
		return
	}
	switch {
	case parsed.IsUnspecified():
		res.Errors = append(res.Errors, field.Invalid(ap, addr, "must not be the unspecified address (0.0.0.0)"))
		return
	case parsed.IsLoopback():
		res.Errors = append(res.Errors, field.Invalid(ap, addr, "must not be a loopback address"))
		return
	case parsed.IsMulticast():
		res.Errors = append(res.Errors, field.Invalid(ap, addr, "must not be a multicast address"))
		return
	}
	key := parsed.String()
	if other, dup := addresses[key]; dup {
		res.Errors = append(res.Errors, field.Duplicate(ap, fmt.Sprintf("%s (already used by host %s)", addr, other)))
	} else {
		addresses[key] = host
	}
}

// reservedLabelPrefixes 是 kphase/控制面自己维护的 label 前缀。用户在这里写
// label 不会报错（合法的 Kubernetes label），但 mark-control-plane 与
// kube-controller-manager 会改写同名键，用户的值会被覆盖或引起抖动，因此给出警告。
var reservedLabelPrefixes = []string{"kubernetes.io/", "node-role.kubernetes.io/"}

// validateHostLabels 用 Kubernetes 的规则校验 label key/value：非法 label 会由
// mark-control-plane 在 apiserver 端拒绝，整个对账循环失败，而不是只丢这一项。
func validateHostLabels(res *ValidationResult, h Host, hp *field.Path) {
	for _, k := range slices.Sorted(maps.Keys(h.Labels)) {
		v := h.Labels[k]
		lp := hp.Child("labels").Key(k)
		if errs := content.IsLabelKey(k); len(errs) > 0 {
			res.Errors = append(res.Errors, field.Invalid(lp, k, "label key must be a qualified name (e.g. topology.kubernetes.io/zone): "+strings.Join(errs, "; ")))
		}
		if errs := content.IsLabelValue(v); len(errs) > 0 {
			res.Errors = append(res.Errors, field.Invalid(lp, v, "label value is invalid: "+strings.Join(errs, "; ")))
		}
		for _, prefix := range reservedLabelPrefixes {
			if strings.HasPrefix(k, prefix) {
				res.warnf("%s: prefix %q is managed by kphase/control plane; values here may be overwritten", lp.String(), prefix)
				break
			}
		}
	}
}

// validateHostTaints 校验 hosts[].taints 的 "key[=value]:Effect" 形式。
// 必须同时校验 key、value 与 effect：非法 effect 会一路渲染进 kubelet 配置
// （RegisterWithTaints），要到 kubelet 启动失败才暴露；写入 Node 的
// mark-control-plane 路径在 kubelet 起不来之后已经跑不到。key/value 按
// Kubernetes label 规则校验，apiserver 在 kubelet 注册时用同一套规则。
// 解析逻辑与 profile/markcontrolplane 共用 ParseTaint，避免三处语义漂移。
func validateHostTaints(res *ValidationResult, h Host, hp *field.Path) {
	for i, raw := range h.Taints {
		tp := hp.Child("taints").Index(i)
		key, value, _, err := ParseTaint(raw)
		if err != nil {
			res.Errors = append(res.Errors, field.Invalid(tp, raw, err.Error()))
			continue
		}
		if errs := content.IsLabelKey(key); len(errs) > 0 {
			res.Errors = append(res.Errors, field.Invalid(tp, raw, "taint key must be a qualified name: "+strings.Join(errs, "; ")))
		}
		if errs := content.IsLabelValue(value); len(errs) > 0 {
			res.Errors = append(res.Errors, field.Invalid(tp, raw, "taint value is invalid: "+strings.Join(errs, "; ")))
		}
	}
}

func roleStrings() []string {
	out := make([]string, 0, len(AllRoles))
	for _, r := range AllRoles {
		out = append(out, string(r))
	}
	return out
}
