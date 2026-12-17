package safepath

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// systemDirs 是绝不能整体交给 RemoveAll 的目录（精确匹配）。
// 只列"系统自己拥有"的目录；/etc/kubernetes、/var/lib/etcd、/etc/cni 这类
// kphase 受管目录不在这里——它们正是 reset 要删的。
var systemDirs = map[string]struct{}{
	"/":            {},
	"/bin":         {},
	"/boot":        {},
	"/dev":         {},
	"/etc":         {},
	"/etc/systemd": {},
	// systemd unit 目录不能被 --data-dir / purge 整目录删除。
	"/etc/systemd/system":     {},
	"/etc/systemd/user":       {},
	"/lib/systemd/system":     {},
	"/usr/lib/systemd/system": {},
	"/etc/ssh":                {},
	"/home":                   {},
	"/lib":                    {},
	"/lib32":                  {},
	"/lib64":                  {},
	"/media":                  {},
	"/mnt":                    {},
	"/opt":                    {},
	"/proc":                   {},
	"/root":                   {},
	"/run":                    {},
	"/sbin":                   {},
	"/srv":                    {},
	"/sys":                    {},
	"/tmp":                    {},
	"/usr":                    {},
	"/usr/bin":                {},
	"/usr/lib":                {},
	"/usr/lib64":              {},
	"/usr/local":              {},
	"/usr/local/bin":          {},
	"/usr/sbin":               {},
	"/usr/share":              {},
	"/var":                    {},
	"/var/cache":              {},
	"/var/lib":                {},
	"/var/local":              {},
	"/var/lock":               {},
	"/var/log":                {},
	"/var/run":                {},
	"/var/spool":              {},
	"/var/tmp":                {},
}

// minDepth 是可删除路径的最小层数（"/a/b" 为 2 层）。
// 单层路径（/etc、/usr、/data）整体删除永远不是 kphase 该做的事。
const minDepth = 2

// AssertRemovable 报告 path 是否可以作为 RemoveAll 的目标。
//
// 拒绝：相对路径、空路径、非规范形式（含 ".."、"."、重复分隔符、尾部 "/"）、
// 层数不足、系统目录。
func AssertRemovable(path string) error {
	if path == "" {
		return fmt.Errorf("拒绝操作空路径")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("拒绝操作相对路径 %q", path)
	}
	if clean := filepath.Clean(path); clean != path {
		return fmt.Errorf("拒绝操作非规范路径 %q（规范形式为 %q；请改用规范路径）", path, clean)
	}
	if path == string(filepath.Separator) {
		return fmt.Errorf("拒绝操作根目录 %s", path)
	}
	if _, bad := systemDirs[path]; bad {
		return fmt.Errorf("拒绝操作系统目录 %q", path)
	}
	if depth(path) < minDepth {
		return fmt.Errorf("拒绝操作 %q：层级过浅，不是 kphase 受管目录", path)
	}
	return nil
}

// AssertKphaseHome 在 AssertRemovable 之上，对 --data-dir 追加一条：
// 要么目录名就是 kphase（默认布局 /usr/local/kphase），要么至少三层深。
// 这挡住 `--data-dir /etc`、`--data-dir /home` 这类"手一滑指向系统目录"的输入，
// 同时仍允许 /opt/kphase、/var/lib/kp 这类自定义位置。
func AssertKphaseHome(path string) error {
	if err := AssertRemovable(path); err != nil {
		return err
	}
	if filepath.Base(path) != "kphase" && depth(path) < minDepth+1 {
		return fmt.Errorf("--data-dir %q 过浅：请使用以 kphase 命名或至少 %d 层的目录", path, minDepth+1)
	}
	return nil
}

// unitNamePattern 是 systemd unit 的合法名字：不含路径分隔符、空白与引号，
// 以 .service/.socket/.target/.timer/.mount/.path/.device/.scope/.slice 结尾。
var unitNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.@:\\-]+\.(service|socket|target|timer|mount|path|device|scope|slice)$`)

// ValidateUnitName 校验一个 systemd unit 名。
// 它同时是 reset --purge 删除 unit 文件的路径片段，因此绝不能含 "/" 或 ".."。
func ValidateUnitName(name string) error {
	if name == "" {
		return fmt.Errorf("unit 名不能为空")
	}
	if strings.ContainsAny(name, `/\ '"`) {
		return fmt.Errorf("unit 名 %q 不能包含路径分隔符、空白或引号", name)
	}
	if !unitNamePattern.MatchString(name) {
		return fmt.Errorf("unit 名 %q 不是合法的 systemd unit 名（形如 my-runtime.service）", name)
	}
	if strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		return fmt.Errorf("unit 名 %q 不能以 . 开头或包含 ..", name)
	}
	return nil
}

// unitDir 是 kphase 写 unit 文件的唯一目录。
const unitDir = "/etc/systemd/system/"

// AssertUnitPath 报告 path 是否是 kphase 可以删除/写入的 unit 文件路径。
// 调用方先用 ValidateUnitName 校验名字，这里再做一次防御：拼接结果必须
// 规范且仍在 unitDir 之下（挡住 "../" 穿越）。
func AssertUnitPath(path string) error {
	if !strings.HasPrefix(path, unitDir) {
		return fmt.Errorf("unit 文件 %q 不在 %s 之下", path, unitDir)
	}
	if clean := filepath.Clean(path); clean != path {
		return fmt.Errorf("unit 文件路径 %q 不是规范形式（%q）", path, clean)
	}
	rest := strings.TrimPrefix(path, unitDir)
	if rest == "" || strings.Contains(rest, "/") {
		return fmt.Errorf("unit 文件 %q 必须直接位于 %s 之下", path, unitDir)
	}
	return ValidateUnitName(rest)
}

// depth 返回绝对路径的层数（"/a/b" → 2）。
func depth(path string) int {
	rel := strings.Trim(path, string(filepath.Separator))
	if rel == "" {
		return 0
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}
