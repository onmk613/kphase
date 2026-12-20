package etcd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
)

// TestEtcdHelpRenders：命令组与三条子命令的帮助都能渲染，并列出各自的 flag。
func TestEtcdHelpRenders(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"etcd", "--help"}, []string{"snapshot", "Usage:"}},
		{[]string{"etcd", "snapshot", "--help"}, []string{"create", "verify", "restore"}},
		{[]string{"etcd", "snapshot", "create", "--help"}, []string{"<file>", "--output", "--dry-run", "--data-dir", "-f, --config"}},
		{[]string{"etcd", "snapshot", "verify", "--help"}, []string{"<file>", "--output", "--data-dir"}},
		{[]string{"etcd", "snapshot", "restore", "--help"}, []string{"<file>", "--force", "--cluster-quiesced", "--assume-yes", "--dry-run", "--output"}},
	}
	for _, tc := range cases {
		out, err := executeEtcd(t, tc.args...)
		if err != nil {
			t.Fatalf("kphase %s: %v\n%s", strings.Join(tc.args, " "), err, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("kphase %s --help 缺少 %q:\n%s", strings.Join(tc.args, " "), want, out)
			}
		}
	}
}

// TestEtcdGroupRequiresSubcommand：命令组不带子命令时报错。
func TestEtcdGroupRequiresSubcommand(t *testing.T) {
	if out, err := executeEtcd(t); err == nil || !strings.Contains(err.Error(), "requires a subcommand") {
		t.Fatalf("kphase etcd 应要求子命令：%v\n%s", err, out)
	}
	if out, err := executeEtcd(t, "snapshot"); err == nil {
		t.Fatalf("kphase etcd snapshot 应要求子命令：%v\n%s", err, out)
	}
}

// TestSnapshotCreateAndRestoreRequireRoot：create/restore 打 root 标记，verify 不打。
func TestSnapshotCreateAndRestoreRequireRoot(t *testing.T) {
	group := New(options.Default())
	var snapshot *cobra.Command
	for _, c := range group.Commands() {
		if c.Name() == "snapshot" {
			snapshot = c
		}
	}
	if snapshot == nil {
		t.Fatal("etcd 命令组缺少 snapshot")
	}
	for path, want := range map[string]bool{"create": true, "restore": true, "verify": false} {
		var cmd *cobra.Command
		for _, leaf := range snapshot.Commands() {
			if leaf.Name() == path {
				cmd = leaf
			}
		}
		if cmd == nil {
			t.Fatalf("找不到 etcd snapshot %s", path)
		}
		if got := cmd.Annotations[options.AnnotationRequiresRoot] == "true"; got != want {
			t.Errorf("etcd snapshot %s requires-root = %v，期望 %v", path, got, want)
		}
	}
}
