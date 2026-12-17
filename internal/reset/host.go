package reset

import (
	"context"
	"strings"
)

// HostFS 是本机文件系统/挂载点的可注入端口。
// reset 只会通过它备份、删除和卸载挂载点：
// 真实实现（linux）直接操作主机，其他平台返回明确错误，
// 注入内存实现即可断言"删了哪些路径、卸载了哪些挂载点"。
type HostFS interface {
	// Exists 报告路径是否存在。
	Exists(path string) bool
	// CopyTree 递归复制目录（保持权限），用于 PKI 备份。
	CopyTree(ctx context.Context, src, dst string) error
	// RemoveAll 递归删除文件或目录。
	RemoveAll(ctx context.Context, path string) error
	// ListMounts 返回挂载点列表（prefix 非空时只返回以其开头的挂载点）。
	ListMounts(ctx context.Context, prefix string) ([]string, error)
	// Unmount 卸载一个挂载点；已经卸载时返回 nil。
	Unmount(ctx context.Context, target string) error
}

// 删除/卸载目标路径的守卫统一走 safepath.AssertRemovable（见 host_linux.go）：
// 真实实现拒绝空路径、相对路径、非规范路径（含 ".."）、层级过浅与系统目录，
// reset 不再维护第二套"看起来像受管路径"的判断。

// unescapeMount 还原 mountinfo 里的八进制转义（\040 空格、\011 tab、\012 换行、\134 反斜杠）。
func unescapeMount(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	replacer := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return replacer.Replace(s)
}

// isMountUnderPrefix 判断 mount 是否就是 prefix 或位于其下。
// 不能只用 strings.HasPrefix：/var/lib/kubelet 会把 /var/lib/kubelet2 也
// 当成子挂载并 MNT_DETACH，误卸载无关数据盘。
func isMountUnderPrefix(mount, prefix string) bool {
	if prefix == "" {
		return true
	}
	return mount == prefix || strings.HasPrefix(mount, strings.TrimSuffix(prefix, "/")+"/")
}
