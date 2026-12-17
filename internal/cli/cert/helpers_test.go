package cert_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli"
	"github.com/onmk613/kphase/internal/cli/options"
)

// executeRoot 在测试进程内执行一条 kphase 命令。
func executeRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := cli.NewRootCmd()
	// 测试以普通用户运行：去掉命令树上的 root 标记，守卫本身由 options 包的单测覆盖。
	stripRootCheck(root)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func stripRootCheck(cmd *cobra.Command) {
	delete(cmd.Annotations, options.AnnotationRequiresRoot)
	for _, child := range cmd.Commands() {
		stripRootCheck(child)
	}
}
