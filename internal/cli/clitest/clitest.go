// Package clitest 提供 CLI 测试共用的命令执行辅助函数。
package clitest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
)

// ExecuteRoot 用给定参数运行由 newRoot 构造的命令树，并返回写入其输出流的全部内容。
// 集成测试以普通用户运行完整命令树：去掉命令树上的 root 标记，
// 守卫本身由 options 包的单测覆盖。
func ExecuteRoot(t *testing.T, newRoot func() *cobra.Command, args ...string) (string, error) {
	t.Helper()
	root := newRoot()
	StripRootCheck(root)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// StripRootCheck 递归去掉命令树上的 root 校验标记。
func StripRootCheck(cmd *cobra.Command) {
	delete(cmd.Annotations, options.AnnotationRequiresRoot)
	for _, child := range cmd.Commands() {
		StripRootCheck(child)
	}
}
