package options

import (
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func run(t *testing.T, cmd *cobra.Command, args ...string) error {
	t.Helper()
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	cmd.SetArgs(args)
	return cmd.Execute()
}

func newTestRoot() *cobra.Command {
	root := &cobra.Command{
		Use:               "kphase",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return CheckRoot(cmd) },
	}
	write := &cobra.Command{Use: "write", RunE: func(*cobra.Command, []string) error { return nil }}
	read := &cobra.Command{Use: "read", RunE: func(*cobra.Command, []string) error { return nil }}
	root.AddCommand(RequireRoot(write), read)
	return root
}

func TestCheckRootRejectsNonRootOnMarkedCommand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时无法验证非 root 拒绝路径")
	}
	root := newTestRoot()
	err := run(t, root, "write")
	if err == nil || !strings.Contains(err.Error(), "must run as root") || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("非 root 执行写命令应被拒绝并提示 sudo，实际 %v", err)
	}
	if err := run(t, root, "read"); err != nil {
		t.Fatalf("只读命令不应受 root 守卫影响：%v", err)
	}
}

func TestCheckRootAllowsUnmarkedCommand(t *testing.T) {
	if err := run(t, newTestRoot(), "read"); err != nil {
		t.Fatalf("未打标命令不应检查 root：%v", err)
	}
}

func TestCheckRootInheritsMarkFromParentGroup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时无法验证拒绝路径")
	}
	root := &cobra.Command{
		Use:               "kphase",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return CheckRoot(cmd) },
	}
	group := &cobra.Command{Use: "group"}
	leaf := &cobra.Command{Use: "leaf", RunE: func(*cobra.Command, []string) error { return nil }}
	group.AddCommand(leaf)
	root.AddCommand(RequireRoot(group))
	if err := run(t, root, "group", "leaf"); err == nil {
		t.Fatal("父组打标后子命令也应被拒绝")
	}
}

// TestCheckRootSkipsReadOnlyFlag 固定 "同一命令的只读模式可以豁免 root"：
// `bundle load --check` 不写盘，非 root 也应可用。
func TestCheckRootSkipsReadOnlyFlag(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("以 root 运行时无法验证非 root 路径")
	}
	root := &cobra.Command{
		Use:               "kphase",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return CheckRoot(cmd) },
	}
	write := &cobra.Command{Use: "write", RunE: func(*cobra.Command, []string) error { return nil }}
	write.Flags().Bool("check", false, "")
	root.AddCommand(RequireRootExcept(write, "check"))

	if err := run(t, root, "write"); err == nil {
		t.Fatal("不带 --check 时非 root 应被拒绝")
	}
	if err := run(t, root, "write", "--check"); err != nil {
		t.Fatalf("--check 是只读模式，不应要求 root：%v", err)
	}
}
