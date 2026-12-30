package options

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// AnnotationRequiresRoot 标记"必须以 root 运行"的命令。
// 守卫在 root 的 PersistentPreRunE 统一执行，而不是让每个 RunE 自己记得检查。
//
// 它是体验守卫而不是安全边界：真正的保护一直是文件权限（/etc/kubernetes、
// /usr/local/kphase 都是 root 所有）。没有它，非 root 执行 init/join/reset
// 会在第一个写操作处得到"请等另一个 init/join…结束后重试"这种与真实原因
// 无关的错误。
const AnnotationRequiresRoot = "kphase.io/requires-root"

// AnnotationRootSkipFlag 指定一个本地 bool flag：它为 true 时跳过 root 守卫。
// 用于同一命令里的只读模式，例如 `bundle load --check`。
const AnnotationRootSkipFlag = "kphase.io/root-skip-flag"

// RequireRoot 给命令打上 root 要求标记。
func RequireRoot(cmd *cobra.Command) *cobra.Command {
	if cmd == nil {
		return cmd
	}
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[AnnotationRequiresRoot] = "true"
	return cmd
}

// RequireRootExcept 给命令打 root 标记，但 skipFlag 为 true 时放行（只读模式）。
func RequireRootExcept(cmd *cobra.Command, skipFlag string) *cobra.Command {
	if cmd == nil {
		return cmd
	}
	RequireRoot(cmd)
	cmd.Annotations[AnnotationRootSkipFlag] = skipFlag
	return cmd
}

// CheckRoot 对带标记的命令执行 root 检查。
// 子命令继承父命令的标记：`kphase cert timer install` 的父组打标即可。
func CheckRoot(cmd *cobra.Command) error {
	if cmd == nil {
		return nil
	}
	required := false
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[AnnotationRequiresRoot] == "true" {
			required = true
			break
		}
	}
	// 只读模式可以豁免：标记里指定了 flag 且它为 true 时直接放行。
	for c := cmd; c != nil; c = c.Parent() {
		flag := c.Annotations[AnnotationRootSkipFlag]
		if flag == "" {
			continue
		}
		if f := cmd.Flags().Lookup(flag); f != nil && f.Value.String() == "true" {
			return nil
		}
		break
	}
	if !required || os.Geteuid() == 0 {
		return nil
	}
	return fmt.Errorf("%s must run as root (it writes /etc/kubernetes and /usr/local/kphase and manages system services): use sudo kphase with the same arguments", cmd.CommandPath())
}
