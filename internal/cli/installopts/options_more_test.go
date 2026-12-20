package installopts

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	installpkg "github.com/onmk613/kphase/internal/install"
	_ "github.com/onmk613/kphase/internal/phase/builtin"
	"github.com/onmk613/kphase/internal/util/output"
)

func TestOptionsForCarriesJoinSecret(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	cluster := clusterconfig.DefaultCluster()

	join := &clusterconfig.JoinSecret{
		Role:  clusterconfig.RoleWorker,
		Token: "abcdef.0123456789abcdef",
	}
	io, err := OptionsFor(opts, cluster, join, false)
	if err != nil {
		t.Fatalf("OptionsFor: %v", err)
	}
	if io.JoinSecret != join {
		t.Fatalf("JoinSecret 未原样传递: %+v", io.JoinSecret)
	}
}

func TestRunInstallDryRunDoesNotExecute(t *testing.T) {
	cluster := clusterconfig.DefaultCluster()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Node = cluster.Cluster.Hosts[0].Name
	opts.AllowAddressMismatch = true
	opts.DryRun = true

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	result, ran, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionInit, nil, nil)
	if err != nil {
		t.Fatalf("RunInstall dry-run: %v", err)
	}
	if ran {
		t.Fatal("dry-run 不应执行 phase")
	}
	if result != nil {
		t.Fatalf("dry-run 不应返回执行结果: %+v", result)
	}
}

// TestRunInstallDryRunPrintsPhasePreview 锁定 dry-run 的契约：Runner 在 dry-run
// 下只执行 Check 与 DescribeDryRun，逐 phase 输出只读预览，不调用 phase.Run。
func TestRunInstallDryRunPrintsPhasePreview(t *testing.T) {
	cluster := clusterconfig.DefaultCluster()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Node = cluster.Cluster.Hosts[0].Name
	opts.AllowAddressMismatch = true
	opts.DryRun = true
	var stdout bytes.Buffer
	opts.Reporter = &output.Console{Out: &stdout, Err: io.Discard}

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	if _, ran, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionInit, nil, nil); err != nil {
		t.Fatalf("RunInstall dry-run: %v", err)
	} else if ran {
		t.Fatal("dry-run 不应执行 phase")
	}
	out := stdout.String()
	if !strings.Contains(out, "phase preflight:") || !strings.Contains(out, "dry-run") {
		t.Fatalf("dry-run 应输出逐 phase 预览，实际:\n%s", out)
	}
}

// TestRunInstallPlanFollowsProgressStream 锁定“stdout 只留正文”的前提：
// 进度改到 stderr 时，安装计划也不能再写到 stdout，否则 join 命令会被污染。
func TestRunInstallPlanFollowsProgressStream(t *testing.T) {
	cluster := clusterconfig.DefaultCluster()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Node = cluster.Cluster.Hosts[0].Name
	opts.AllowAddressMismatch = true
	opts.DryRun = true
	opts.Reporter = &output.Console{Out: io.Discard, Err: io.Discard}
	opts.Reporter.SetProgressToStderr(true)

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if _, _, err := RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionInit, nil, nil); err != nil {
		t.Fatalf("RunInstall: %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("计划不应写到 stdout:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Phase order:") {
		t.Fatalf("计划应写到 stderr:\n%s", stderr.String())
	}
}
