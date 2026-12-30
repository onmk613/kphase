package bom

import (
	"fmt"
	"strconv"
	"strings"
)

// Release 是一个 kphase 发行版本：v<k8s>-kp.<n>.<m>。
// 例：vX.Y.Z-kp.N.M → Kubernetes=vX.Y.Z, Patch=N, Revision=M。
type Release struct {
	// Kubernetes 是上游 Kubernetes 版本，例如 "vX.Y.Z"。
	Kubernetes string
	// Patch 是 kphase patch 号（kp.N 中的 N）。0 表示该版本不是 kphase 发行版
	// （纯上游版本）。
	Patch int
	// Revision 是同一物料线上的修订号（kp.N.M 中的 M）。M 只用于不改变物料
	// 内容的变更（kphase 自身修复、CLI、cluster.yaml 结构等）；物料内容变化
	// 必须递增 Patch 并让 M 归 0。
	Revision int
}

// ParseRelease 解析 kphase 发行版本字符串。
// kp.N.M 的 N 必须是不带前导零、不带符号的正十进制整数（"01"、"+1" 都拒绝）：
// 它会进入 release 字符串，而 release 是物料目录与节点记录的键，同一个数
// 不能有两种写法。
//
// 两种写法都接受：v1.37.4-kp.1（等价于 kp.1.0）与 v1.37.4-kp.1.2。
// String() 统一输出三段式，避免同一个版本有两种规范写法。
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
		patch, revision, err := parsePatchAndRevision(after)
		if err != nil {
			return Release{}, fmt.Errorf("invalid kphase release %q: %w", raw, err)
		}
		r.Patch = patch
		r.Revision = revision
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

// parsePatchAndRevision 解析 kp.N 或 kp.N.M。
// N 只允许十进制数字串，不能有前导零，且 >= 1；M 允许为 0，同样不允许前导零。
// 以前用 strconv.Atoi，它会接受 "+1"、"01" 这类写法。
func parsePatchAndRevision(s string) (patch, revision int, err error) {
	patchPart := s
	revisionPart := ""
	if before, after, ok := strings.Cut(s, "."); ok {
		if strings.Contains(after, ".") {
			return 0, 0, fmt.Errorf("patch %q must be kp.<n> or kp.<n>.<m>", s)
		}
		patchPart, revisionPart = before, after
	}
	n, err := parsePositiveInt(patchPart)
	if err != nil {
		return 0, 0, fmt.Errorf("patch %q must be a positive integer", patchPart)
	}
	if revisionPart == "" {
		return n, 0, nil
	}
	m, err := parseNonNegativeInt(revisionPart)
	if err != nil {
		return 0, 0, fmt.Errorf("revision %q must be a non-negative integer", revisionPart)
	}
	return n, m, nil
}

func parsePositiveInt(s string) (int, error) {
	n, err := parseNonNegativeInt(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("not a positive integer")
	}
	return n, nil
}

func parseNonNegativeInt(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a decimal integer")
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("leading zero")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("not a non-negative integer")
	}
	return n, nil
}

// String 实现 fmt.Stringer。
// kphase 发行版统一输出 kp.<patch>.<revision>，未声明修订号时补 0。
func (r Release) String() string {
	if r.Patch > 0 {
		return fmt.Sprintf("%s-kp.%d.%d", r.Kubernetes, r.Patch, r.Revision)
	}
	return r.Kubernetes
}

// MaterialLine 返回物料线标识：v<k8s>-kp.<patch>。
// 同一物料线上的所有修订（kp.N.*）默认共享同一份官方物料。
func (r Release) MaterialLine() string {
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
