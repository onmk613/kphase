package cli

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/clitest"
)

// TestModeSpecificFlagsRejected 固定“参数只在某个模式下有意义”时的行为：
// 不能静默忽略，必须在开始操作前报错。
func TestModeSpecificFlagsRejected(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"version short+output", []string{"version", "--short", "--output", "json"}, "--short and --output"},
		{"config default table", []string{"config", "default", "--output", "table"}, "supports only --output json|yaml"},
		{"list archive arch", []string{"bundle", "list", "/nonexistent.tar.zst", "--arch", "amd64"}, "archive mode does not support --arch"},
		{"list archive config", []string{"bundle", "list", "/nonexistent.tar.zst", "-f", "c.yaml"}, "archive mode does not support -f/--config"},
		{"load check + overwrite", []string{"bundle", "load", "/nonexistent.tar.zst", "--check", "--overwrite"}, "--check only verifies the archive"},
		{"reset kubeconfig without leave", []string{"reset", "--kubeconfig", "/tmp/x", "-y"}, "--kubeconfig is only used with --leave"},
		{"reset force-leave without leave", []string{"reset", "--force-leave", "-y"}, "--force-leave is only used with --leave"},
		{"token invalid role", []string{"token", "create", "--role", "etcd"}, "supports only worker or master"},
		{"repair diff + only", []string{"node", "repair", "--diff", "--only", "kubelet"}, "--diff and --only"},
		{"pack fetch-images without images", []string{"bundle", "pack", "--fetch-images", "--offline"}, "--fetch-images can only be used with --images"},
		{"pack offline e fetch", []string{"bundle", "pack", "--images", "--offline", "--fetch-images"}, "conflicts with --fetch-images=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := clitest.ExecuteRoot(t, NewRootCmd, tc.args...)
			if err == nil {
				t.Fatalf("kphase %s 应该失败，实际输出:\n%s", strings.Join(tc.args, " "), out)
			}
			if !strings.Contains(err.Error(), tc.want) && !strings.Contains(out, tc.want) {
				t.Fatalf("错误信息应包含 %q，got err=%v out=%s", tc.want, err, out)
			}
		})
	}
}

// TestRequiredFlags 固定“实际必填”的参数必须由 cobra 在进入 RunE 前拦截。
func TestRequiredFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"join credentials", []string{"join"}, "token"},
		{"pki ca", []string{"cert", "pki", "issue", "--cn", "x", "--san", "x"}, "ca"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := clitest.ExecuteRoot(t, NewRootCmd, tc.args...)
			if err == nil {
				t.Fatalf("kphase %s 缺少必填参数也必须失败:\n%s", strings.Join(tc.args, " "), out)
			}
			if !strings.Contains(err.Error(), tc.want) && !strings.Contains(out, tc.want) {
				t.Fatalf("错误信息应提到 %q，got err=%v out=%s", tc.want, err, out)
			}
		})
	}
}
