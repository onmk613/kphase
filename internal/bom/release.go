package bom

import (
	"fmt"
	"strconv"
	"strings"
)

// Release 是一个 kphase 发行版本：v<k8s>-kp.<n>。
// 例：vX.Y.Z-kp.N → Kubernetes=vX.Y.Z, Patch=N。
type Release struct {
	// Kubernetes 是上游 Kubernetes 版本，例如 "vX.Y.Z"。
	Kubernetes string
	// Patch 是 kphase patch 号（kp.N 中的 N）。0 表示该版本不是 kphase 发行版
	// （纯上游版本）。
	Patch int
}

// ParseRelease 解析 kphase 发行版本字符串。
// kp.N 的 N 必须是不带前导零、不带符号的正十进制整数（"01"、"+1" 都拒绝）：
// 它会进入 release 字符串，而 release 是物料目录与节点记录的键，同一个数
// 不能有两种写法。
func ParseRelease(s string) (Release, error) {
	raw := s
	if raw != strings.TrimSpace(raw) {
		return Release{}, fmt.Errorf("invalid release %q: surrounding whitespace is not allowed", s)
	}
	if raw == "" {
		return Release{}, fmt.Errorf("empty release version")
	}
	r := Release{}
	base := raw
	if strings.Contains(raw, "-kp") && !strings.Contains(raw, "-kp.") {
		return Release{}, fmt.Errorf("invalid kphase release %q: expected -kp.<n>", raw)
	}
	if before, after, ok := strings.Cut(raw, "-kp."); ok {
		base = before
		n, err := parsePatch(after)
		if err != nil {
			return Release{}, fmt.Errorf("invalid kphase release %q: %w", raw, err)
		}
		r.Patch = n
	}
	if !strings.HasPrefix(base, "v") {
		return Release{}, fmt.Errorf("invalid release %q: must start with 'v'", raw)
	}
	if err := validateSemver(base); err != nil {
		return Release{}, fmt.Errorf("invalid release %q: %w", raw, err)
	}
	r.Kubernetes = base
	return r, nil
}

// parsePatch 解析 kp.N 的 N：只允许十进制数字串，不能有前导零，且 ≥ 1。
// 以前用 strconv.Atoi，它会接受 "+1"、"01" 这类写法。
func parsePatch(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("patch must be a positive integer")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("patch %q must be a positive integer", s)
		}
	}
	if s[0] == '0' {
		return 0, fmt.Errorf("patch %q must not have a leading zero", s)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("patch %q must be a positive integer", s)
	}
	return n, nil
}

// String 实现 fmt.Stringer。
func (r Release) String() string {
	if r.Patch > 0 {
		return fmt.Sprintf("%s-kp.%d", r.Kubernetes, r.Patch)
	}
	return r.Kubernetes
}

// validateSemver 校验 "v<major>.<minor>.<patch>[-<prerelease>][+<build>]"。
// 规则与实现一一对应：
//   - major/minor/patch 必须恰好三段，每段非空、纯数字、无前导零
//     （不接受 v1.31 这种两段写法，也不把 "v1.031" 与 "v1.31" 当成同一版本）；
//   - prerelease/build 的标识符只能由 ASCII 字母、数字和 '-' 组成，
//     以 '.' 分隔且不能为空。它们会参与 release 目录名，不能放过路径分隔符；
//   - build metadata 不参与版本比较，但仍必须是合法的 SemVer 标识符。
//
// 只做校验、不返回解析结果：kphase 不比较版本（"任意 k8s 版本都允许"），
// 这里唯一要保证的是字符串本身合法。
func validateSemver(v string) error {
	raw := v
	s := strings.TrimPrefix(raw, "v")
	// build metadata 不参与版本比较，但仍要校验字符集：release 也是落盘目录名。
	if i := strings.IndexByte(s, '+'); i >= 0 {
		if err := validateSemverIdentifiers(s[i+1:]); err != nil {
			return fmt.Errorf("invalid build metadata %q: %w", s[i+1:], err)
		}
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		if err := validateSemverIdentifiers(s[i+1:]); err != nil {
			return fmt.Errorf("invalid prerelease %q: %w", s[i+1:], err)
		}
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return fmt.Errorf("expected major.minor.patch, got %q", v)
	}
	for _, part := range parts {
		if !isNumericSegment(part) {
			return fmt.Errorf("invalid numeric segment %q in %q (digits only, no leading zero)", part, v)
		}
	}
	return nil
}

// validateSemverIdentifiers 校验 SemVer 中以 '.' 分隔的 prerelease/build 标识符。
// 不接受空标识符，也不接受 '/'、'\\'、空白等会被当作路径或 argv 的字符。
func validateSemverIdentifiers(s string) error {
	if s == "" {
		return fmt.Errorf("identifier list is empty")
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return fmt.Errorf("empty identifier")
		}
		for _, c := range id {
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return fmt.Errorf("identifier %q contains invalid character %q", id, c)
		}
	}
	return nil
}

// isNumericSegment 报告 s 是否是"非空、纯数字、无前导零"的版本号段。
func isNumericSegment(s string) bool {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
