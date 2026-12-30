package install

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/onmk613/kphase/internal/constants"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	hostinitphase "github.com/onmk613/kphase/internal/phase/hostinit"
	renderpkg "github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/output"
)

// runDiff 打印本机受管文件与期望状态的差异，不做任何写操作。
//
// 它复用与 writeDesired 完全相同的渲染路径（同样的身份与配置），
// 因此 --diff 看到的就是下一次 node repair 会写的内容。
// 只比较本机受管文件，不读集群对象；需要 apiserver 的 phase（network 对象、
// addon）不在 diff 范围内。
func runDiff(ctx context.Context, opts *Options, pc *phase.Context, plan *Plan) error {
	spec, err := buildDesiredSpec(pc)
	if err != nil {
		return err
	}
	// 用与 node repair 完全相同的路径计算差异：previous 快照 + 磁盘现实 vs 期望。
	// 只做 Drift(spec) 看不到“这一代不再需要、必须删除”的文件。
	previous, _ := renderpkg.NewStore(opts.Paths).Restore()
	etcdInitialized := opts.Cluster != nil && !opts.Cluster.ControlPlane.Etcd.IsExternal() &&
		etcdapi.DataInitialized(opts.Paths.EtcdData())
	changes := renderpkg.ComputeChanges(renderpkg.OverlayLive(previous, spec), spec)
	changes = filterEtcdBootstrapChanges(changes, etcdInitialized)
	driftCount := len(changes)
	report := opts.Report
	if driftCount == 0 {
		report.Infof("all %d managed files on this machine match the desired state", len(spec.Files))
	} else {
		report.Infof("%d files differ from the desired state (of %d managed files):", driftCount, len(spec.Files))
		reportFileChanges(report, changes)
	}
	// host-init 的文件/sysctl 不在 render.Spec 里；在真实主机上顺带做一次只读校验。
	driftCount += verifyHostBaseline(ctx, opts, plan, report)
	if driftCount > 0 && opts.DiffExitCode {
		return fmt.Errorf("%w (%d differences)", ErrDiffFound, driftCount)
	}
	return nil
}

// reportFileChanges 打印每个受管文件的变更，并对非删除/非秘密文件展示短 diff。
func reportFileChanges(report output.Reporter, changes []renderpkg.FileChange) {
	for _, ch := range changes {
		report.Infof("%s  %s", changeLabel(ch.Kind), ch.File.Path)
		if ch.Kind == renderpkg.ChangeRemoved || ch.File.Secret {
			continue
		}
		live, err := os.ReadFile(ch.File.Path)
		if err != nil {
			continue
		}
		for _, line := range shortLineDiff(live, ch.File.Content, 6) {
			report.Infof("    %s", line)
		}
	}
}

// verifyHostBaseline 只读校验 host-init 步骤（hook/module 等不在 render.Spec
// 里），返回发现的差异数。路径前缀（Root != ""）下跳过：hostinit 的路径是
// 真实主机的绝对路径。
func verifyHostBaseline(ctx context.Context, opts *Options, plan *Plan, report output.Reporter) int {
	if opts.Paths.Root != "" || opts.Cluster == nil {
		return 0
	}
	host, ok := opts.Cluster.Cluster.Hosts.FindHost(plan.ConfigName)
	if !ok {
		return 0
	}
	steps, err := hostinit.Plan(opts.Cluster, host)
	if err != nil {
		return 0
	}
	applier := hostinitphase.NewApplier()
	// 带 journal 校验：hook/module 步骤只有在有"已执行"凭据时才可能通过，
	// 否则 --diff 会把它们一律当作已收敛。
	journal, _ := hostinit.Load(opts.Paths.HostInitRecord())
	results, verifyErr := hostinit.VerifyStepsWithJournal(ctx, journal, steps, applier, true)
	if verifyErr != nil {
		report.Warnf("host baseline verification failed: %v", verifyErr)
		return 0
	}
	drift := 0
	for _, r := range results {
		if r.OK {
			continue
		}
		drift++
		report.Infof("diff  host-init/%s  %s", r.Step.ID, r.Step.Title)
	}
	return drift
}

// filterEtcdBootstrapChanges 去掉“已初始化 etcd 的引导参数差异”这种伪变更：
// 与 etcd phase 的 Check 同口径，数据目录已初始化后 --initial-cluster* 不再生效。
// 否则 --diff 会声称会改写 etcd.service，而 node repair 实际跳过它。
func filterEtcdBootstrapChanges(changes []renderpkg.FileChange, initialized bool) []renderpkg.FileChange {
	if !initialized {
		return changes
	}
	out := changes[:0]
	for _, ch := range changes {
		if ch.Kind == renderpkg.ChangeModified && ch.File.Component == constants.ComponentEtcd && ch.Previous != nil {
			if ch.Previous.Mode == ch.File.Mode && etcdapi.ArtifactMatches(ch.Previous.Content, ch.File.Content, true) {
				continue
			}
		}
		out = append(out, ch)
	}
	return out
}

func changeLabel(kind renderpkg.ChangeKind) string {
	switch kind {
	case renderpkg.ChangeAdded:
		return "missing"
	case renderpkg.ChangeRemoved:
		return "stale"
	default:
		return "content"
	}
}

// shortLineDiff 输出“磁盘 → 期望”的短 diff：去掉公共前后缀，只展示变化段，
// 每侧最多 max 行。配置文件的改动通常集中在一小段，这足以定位；完整 diff
// 交给 operator 自己用 diff -u 对比（我们不引入 diff 依赖）。
func shortLineDiff(live, want []byte, max int) []string {
	a := splitLines(live)
	b := splitLines(want)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix &&
		a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	oldMid := a[prefix : len(a)-suffix]
	newMid := b[prefix : len(b)-suffix]
	if len(oldMid) == 0 && len(newMid) == 0 {
		return nil
	}
	out := []string{fmt.Sprintf("@@ from line %d (disk -> desired) @@", prefix+1)}
	for i, line := range oldMid {
		if i >= max {
			out = append(out, fmt.Sprintf("- ... (%d lines total, truncated)", len(oldMid)))
			break
		}
		out = append(out, "- "+line)
	}
	for i, line := range newMid {
		if i >= max {
			out = append(out, fmt.Sprintf("+ ... (%d lines total, truncated)", len(newMid)))
			break
		}
		out = append(out, "+ "+line)
	}
	return out
}

func splitLines(data []byte) []string {
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
