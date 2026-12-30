package hostinit

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `host-init` phase 的名称。
const PhaseName = "host-init"

func init() { phase.MustRegister(&Phase{}) }

// Phase 应用声明式的主机初始化计划。
type Phase struct {
	// Applier 执行变更；为 nil 时使用真实主机的 applier。
	Applier hostinit.Applier
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否需要主机初始化：所有节点都需要。
func (p *Phase) Applies(c *phase.Context) bool {
	_, ok := c.Self()
	return ok
}

// Check 报告本节点是否已经初始化。
// 判据是两条可验证的不变量，而不是"每个步骤都有日志"：
//  1. 存在非空的变更记录（说明 host-init 已经跑过）；
//  2. 全部受管步骤都在位：文件比内容、目录比存在与权限、sysctl 比当前值、
//     内核模块看 /sys/module、hook 看 journal 里的命令摘要。
//
// 不看 swap：kphase 按设计不修改 swap（kubelet 已配 failSwapOn: false）；
// 以"swap 已关闭"为完成判据会让开启 swap 的主机永远重跑 host-init，
// 连带每次重跑用户的 pre-host-init hook。
// Check 只读：不写文件、不执行命令、也不改名损坏的记录（那是 Run 的事）。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	journal := p.journal(c)
	if journal == nil || len(journal.Entries) == 0 {
		return false, nil
	}
	steps, err := p.steps(ctx, c)
	if err != nil {
		return false, err
	}
	applier := p.applier(nil)
	// 复用 Apply 的读/算逻辑；Check 不维护第二套容易漏项（文件/目录/
	// sysctl/模块/hook）的 switch。路径前缀演练（Root != ""）时跳过文件内容校验，
	// 因为路径已被重定位、真实主机文件不应参与比较。
	ok, err := hostinit.VerifyWithJournal(ctx, journal, steps, applier, c.Paths.Root == "")
	if err != nil {
		return false, err
	}
	return ok, nil
}

// applier 返回要使用的 applier，需要时构建真实实现。
func (p *Phase) applier(report func(string, ...any)) hostinit.Applier {
	if p.Applier != nil {
		return p.Applier
	}
	real := hostinit.NewSystemApplier()
	if report != nil {
		real.Report = report
	}
	return real
}

// Run 构建计划并只应用其中尚未在位的步骤（步骤级 diff）。
// 已经在位的文件/sysctl/模块/hook 不会重写或重跑；损坏的 hostinit.json 在写入前
// 改名备份（用注入的时钟），原始内容不会无声丢失。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	report := c.Reporter()
	steps, err := p.steps(ctx, c)
	if err != nil {
		return err
	}
	if c.Paths.Root != "" && p.Applier == nil {
		return fmt.Errorf("host-init modifies the real host and cannot be redirected under a path prefix (Paths.Root); use --dry-run to preview, or run directly on the target host")
	}
	p.preserveCorruptJournal(c)
	applier := p.applier(report.Debugf)
	journal := p.journal(c)
	pending := p.pendingSteps(ctx, c, journal, steps, applier)
	if len(pending) == 0 {
		report.Infof("all %d host changes are already in place; nothing to rewrite", len(steps))
		return nil
	}
	for _, st := range pending {
		report.Debugf("host change %s", st.Title)
	}
	if err := hostinit.ApplyWithOptions(ctx, pending, applier, journal, hostinit.ApplyOptions{
		SkipKernelErrors: true,
		Warnf:            report.Warnf,
	}); err != nil {
		return err
	}
	if err := journal.Save(); err != nil {
		return fmt.Errorf("failed to save host-init record %s: %w", journal.Path, err)
	}
	report.Infof("applied %d host changes (skipped %d already in place); record saved to %s", len(pending), len(steps)-len(pending), journal.Path)
	report.Result(true, "host initialization complete (%d changes)", len(pending))
	return nil
}

// pendingSteps 返回尚未在位、需要执行的步骤。
// 这里总是校验内容：Run 只在生产路径（Root 为空）或注入了 Applier 时执行，
// 前者路径就是真实路径，后者读写都走内存实现；Check 在路径前缀下跳过内容校验的
// 例外不适用于"决定要不要重写"。
// 读取失败不能当成"全部在位"（那会什么都不做），而是按全量应用处理，让 Apply
// 在同一个读取上以明确错误失败。
func (p *Phase) pendingSteps(ctx context.Context, c *phase.Context, journal *hostinit.Journal, steps []hostinit.Step, applier hostinit.Applier) []hostinit.Step {
	pending, err := hostinit.PendingSteps(ctx, journal, steps, applier, true)
	if err != nil {
		c.Reporter().Warnf("host baseline validation failed; applying all changes: %v", err)
		return steps
	}
	return pending
}

// preserveCorruptJournal 在 Run 真正写入之前把无法解析的记录改名备份。
// 损坏的记录不能当成"没有记录"再整份覆盖：那会永久丢掉 /etc/hosts、sysctl、
// 时区、服务状态等还原所需的 Before 值，之后 `kphase reset` 再也回不到原状。
// 只在 Run 里做（Check 必须只读）；时间戳用注入的时钟，保证时间戳稳定。
func (p *Phase) preserveCorruptJournal(c *phase.Context) {
	if c == nil {
		return
	}
	// Load 对"不存在/为空"返回空记录而不是错误，因此任何错误都意味着文件存在
	// 但看不懂（解析失败、版本过高）或读不到。
	path := c.Paths.HostInitRecord()
	_, err := hostinit.Load(path)
	if err == nil {
		return
	}
	broken := path + ".corrupt-" + fsutil.Timestamp(c.Clock())
	if renameErr := os.Rename(path, broken); renameErr != nil {
		c.Reporter().Warnf("failed to parse host-init record %s (%v), and renaming it as a backup also failed (%v); the record will be rebuilt and the original content may be lost", path, err, renameErr)
		return
	}
	c.Reporter().Warnf("failed to parse host-init record %s (%v); backed it up to %s and will rebuild the record", path, err, broken)
}

// steps 构建本节点的计划。
func (p *Phase) steps(_ context.Context, c *phase.Context) ([]hostinit.Step, error) {
	if c.Cluster == nil {
		return nil, fmt.Errorf("host-init: cluster configuration is missing")
	}
	host, ok := c.Self()
	if !ok {
		return nil, fmt.Errorf("host-init: cannot resolve this host in the cluster configuration")
	}
	steps, err := hostinit.Plan(c.Cluster, host)
	if err != nil {
		return nil, err
	}
	return relocate(c, steps), nil
}

// relocate 把计划里的绝对宿主路径改写到路径前缀或自定义 kphase 数据目录下。
// 生产环境 Root 为空；--data-dir 仍需要把 Plan 里的默认 /usr/local/kphase
// 及其子目录改到实际数据目录。没有这一步，自定义目录会去创建默认目录。
func relocate(c *phase.Context, steps []hostinit.Step) []hostinit.Step {
	if c == nil {
		return steps
	}
	out := make([]hostinit.Step, len(steps))
	copy(out, steps)
	for i := range out {
		out[i].Payload = relocatePayload(c.Paths, out[i].Payload)
	}
	return out
}

// relocatePayload 把 typed payload 里的绝对宿主路径改写到 Paths.Root 下。
func relocatePayload(paths constants.Paths, payload any) any {
	kphasePaths := map[string]string{
		constants.KphaseDir:    paths.Kphase(),
		constants.DesiredDir:   paths.Desired(),
		constants.StateDir:     paths.State(),
		constants.ArtifactsDir: paths.Artifacts(),
		constants.BackupDir:    paths.Backup(),
	}
	path := func(p string) string {
		if mapped, ok := kphasePaths[p]; ok {
			return mapped
		}
		if strings.HasPrefix(p, "/") {
			return paths.Resolve(p)
		}
		return p
	}
	switch p := payload.(type) {
	case hostinit.FilePayload:
		p.Path = path(p.Path)
		return p
	case hostinit.DirPayload:
		p.Path = path(p.Path)
		return p
	default:
		return payload
	}
}

// journal 返回变更记录（从磁盘加载；无上下文时用内存实现）。
// 只读：文件不存在、为空或损坏都返回一条指向同一路径的空记录，不改名、不写入；
// 损坏文件的改名备份由 Run 在真正写入之前完成（见 preserveCorruptJournal）。
func (p *Phase) journal(c *phase.Context) *hostinit.Journal {
	if c == nil {
		return hostinit.NewMemory()
	}
	path := c.Paths.HostInitRecord()
	j, err := hostinit.Load(path)
	if err == nil && j != nil {
		return j
	}
	if err != nil {
		// 只读路径上只记 debug；真正的告警与改名备份在 Run 的 preserveCorruptJournal。
		c.Reporter().Debugf("failed to parse host-init record %s (%v); rebuilding from an empty record, and Run will back up the original file before writing", path, err)
	}
	fresh := hostinit.NewMemory()
	fresh.Path = path
	return fresh
}
