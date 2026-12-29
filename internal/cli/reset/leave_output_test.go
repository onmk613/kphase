package reset

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
	kphasereset "github.com/onmk613/kphase/internal/reset"
	"github.com/onmk613/kphase/internal/util/output"
)

func printLeaveOutput(t *testing.T, opts *options.GlobalOptions, res *kphasereset.LeaveResult, message string, runErr error) string {
	t.Helper()
	var out, errOut bytes.Buffer
	opts.Reporter = &output.Console{Out: &out, Err: &errOut}
	printLeaveResult(opts, res, message, runErr)
	return out.String() + errOut.String()
}

// TestPrintLeaveResultSuccessOnlyOnRealSuccess 固定成功文案只在真实成功时出现。
func TestPrintLeaveResultSuccessOnlyOnRealSuccess(t *testing.T) {
	opts := options.Default()
	out := printLeaveOutput(t, opts, &kphasereset.LeaveResult{
		NodeName: "w1", NodeDeleted: true, Reset: true,
	}, "This node has left the cluster", nil)
	for _, want := range []string{"Deleted Node object w1", "Host reset complete", "This node has left the cluster"} {
		if !strings.Contains(out, want) {
			t.Fatalf("成功输出缺少 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, "[fail]") || !strings.Contains(out, "[ok]") {
		t.Fatalf("成功结果应有 ok 标记：\n%s", out)
	}
}

// TestPrintLeaveResultFailureReportsFailure 固定 Leave 失败时不能打印成功文案，
// 也不能把已经发生的部分步骤包装成 Host reset complete。
func TestPrintLeaveResultFailureReportsFailure(t *testing.T) {
	opts := options.Default()
	runErr := errors.New("etcd quorum check failed")
	out := printLeaveOutput(t, opts, &kphasereset.LeaveResult{
		NodeName: "w1", EtcdMemberRemoved: true,
	}, "This node has left the cluster", runErr)
	for _, want := range []string{"[fail]", "has not left the cluster", runErr.Error(), "Removed etcd member w1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("失败输出缺少 %q：\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"Host reset complete", "This node has left the cluster", "[ok]"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("失败输出不应包含 %q：\n%s", forbidden, out)
		}
	}

	out = printLeaveOutput(t, opts, nil, "This node has left the cluster", errors.New("no admin kubeconfig"))
	if !strings.Contains(out, "[fail]") || !strings.Contains(out, "no admin kubeconfig") {
		t.Fatalf("无 LeaveResult 的失败也必须报失败：\n%s", out)
	}
	if strings.Contains(out, "This node has left the cluster") {
		t.Fatalf("无 LeaveResult 的失败不能打印成功文案：\n%s", out)
	}
}

// TestPrintLeaveResultDryRunUsesWouldWording 固定 dry-run 不输出 Host reset complete
// 或 “has left”，而是 would 语义。
func TestPrintLeaveResultDryRunUsesWouldWording(t *testing.T) {
	opts := options.Default()
	opts.DryRun = true
	// Leave 在 dry-run 下仍会调用（dry-run 的）reset 并把 Reset 置为 true。
	out := printLeaveOutput(t, opts, &kphasereset.LeaveResult{
		NodeName: "w1", Reset: true, Skipped: []string{"remove the entry from cluster.yaml"},
	}, "This node has left the cluster", nil)
	if !strings.Contains(out, "dry-run: would leave the cluster and reset this host") {
		t.Fatalf("dry-run 输出必须有 would 语义：\n%s", out)
	}
	if !strings.Contains(out, "Skipped: remove the entry from cluster.yaml") {
		t.Fatalf("dry-run 仍应输出跳过项：\n%s", out)
	}
	for _, forbidden := range []string{"Host reset complete", "This node has left the cluster", "[ok]"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("dry-run 输出不应包含 %q：\n%s", forbidden, out)
		}
	}
}

// TestPrintLeaveResultDryRunFailureStillFails 固定 dry-run 中真实失败仍报失败，
// 不用 would 掩盖。
func TestPrintLeaveResultDryRunFailureStillFails(t *testing.T) {
	opts := options.Default()
	opts.DryRun = true
	out := printLeaveOutput(t, opts, nil, "This node has left the cluster", errors.New("missing client"))
	if !strings.Contains(out, "[fail]") || strings.Contains(out, "would leave the cluster") {
		t.Fatalf("dry-run 失败应报 fail 而非 would：\n%s", out)
	}
}

func newLeaveCLIFixture(t *testing.T, client kubernetes.Interface) (*options.GlobalOptions, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	var out, errOut bytes.Buffer
	opts.Reporter = &output.Console{Out: &out, Err: &errOut}
	if err := identity.NewStore(opts.Paths().Kphase()).Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-1", HostName: "w1", NodeName: "w1", Address: "192.0.2.11",
		Roles: []clusterconfig.Role{clusterconfig.RoleWorker}, Release: "test",
	}); err != nil {
		t.Fatalf("save local identity: %v", err)
	}
	return opts, &out, &errOut
}

func executeLeaveCLI(t *testing.T, opts *options.GlobalOptions, client kubernetes.Interface, args ...string) error {
	t.Helper()
	cmd := newWithClient(opts, func(*options.GlobalOptions) (kubernetes.Interface, error) {
		return client, nil
	})
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

// TestRunLeaveDryRunDoesNotClaimHostReset 从实际 reset --leave 入口固定 dry-run
// 的摘要输出：不能出现 Host reset complete 或成功离群文案，必须是 would。
func TestRunLeaveDryRunDoesNotClaimHostReset(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}})
	opts, out, errOut := newLeaveCLIFixture(t, client)
	if err := executeLeaveCLI(t, opts, client, "--leave", "--dry-run", "--assume-yes"); err != nil {
		t.Fatalf("reset --leave --dry-run: %v", err)
	}
	combined := out.String() + errOut.String()
	if !strings.Contains(combined, "dry-run: would leave the cluster and reset this host") {
		t.Fatalf("reset --leave --dry-run 缺少 would 摘要：\n%s", combined)
	}
	for _, forbidden := range []string{"Host reset complete", "This node has left the cluster", "[ok]"} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("reset --leave --dry-run 不应输出 %q：\n%s", forbidden, combined)
		}
	}
}

// TestRunLeaveFailureReportsFailure 从实际 reset --leave 入口固定 Leave 失败
// 时输出 Result(false...) 而不是成功文案。
func TestRunLeaveFailureReportsFailure(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}})
	client.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	opts, out, errOut := newLeaveCLIFixture(t, client)
	if err := executeLeaveCLI(t, opts, client, "--leave", "--assume-yes"); err == nil {
		t.Fatal("cordon 失败时 reset --leave 必须返回错误")
	}
	combined := out.String() + errOut.String()
	for _, want := range []string{"[fail]", "has not left the cluster", "apiserver unavailable"} {
		if !strings.Contains(combined, want) {
			t.Fatalf("失败输出缺少 %q：\n%s", want, combined)
		}
	}
	for _, forbidden := range []string{"Host reset complete", "This node has left the cluster", "[ok]"} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("失败输出不应包含 %q：\n%s", forbidden, combined)
		}
	}
}
