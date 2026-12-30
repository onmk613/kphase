package phase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/onmk613/kphase/internal/util/output"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// Options 控制一次 phase 运行的行为。
type Options struct {
	// Only 把执行限制在指定的 phase（空表示所有适用的）。
	Only []string
	// Scope 指定用于续跑的状态文件名，例如 "install"。
	Scope string
}

// Runner 执行 phase，按顺序运行、记录续跑状态；不重试、不做跨 phase 回滚。
type Runner struct {
	Registry *Registry
	State    Store
}

// NewRunner 返回由给定注册表和状态存储支撑的 runner。
func NewRunner(reg *Registry, store Store) *Runner {
	return &Runner{Registry: reg, State: store}
}

// Run 执行选中的 phase。
// 语义：
//   - Applies=false 的 phase 直接跳过（例如 worker 上的 cluster-init）；
//   - Check=true 的 phase 视为已完成，更新状态后跳过（幂等、可续跑）；
//   - 任一 phase 失败即返回（不重试、不做跨 phase 回滚）：每个 phase 自己保证
//     幂等，失败后用同一条命令续跑即可；需要回滚的 phase 在自身 Run 内完成
//     （例如 kubelet phase 的 render.Rollback）；
//   - DryRun 只执行 Check 并报告将要做的动作。
func (r *Runner) Run(ctx context.Context, c *Context, opts Options) (Summary, error) {
	var summary Summary
	if r.Registry == nil {
		return summary, errors.New("phase runner has no registry")
	}
	phases, err := r.Registry.Select(opts.Only)
	if err != nil {
		return summary, err
	}
	report := c.Reporter()

	for i, p := range phases {
		res, record := r.runPhase(ctx, p, c, report, i+1, len(phases))
		summary.Results = append(summary.Results, res)
		if record {
			if err := r.record(c, opts.Scope, res); err != nil {
				report.Warnf("failed to record phase state: %v", err)
			}
		}
		if res.Err != nil {
			summary.Failed = p.Name()
			return summary, summary.Error()
		}
		if res.Pending {
			summary.Pending = append(summary.Pending, p.Name())
		}
	}
	return summary, nil
}

// runPhase 执行（或跳过）一个 phase，返回结果以及是否需要落 phase 状态。
// 语义见 Run 的说明；dry-run 只执行 Check 并输出预览。
func (r *Runner) runPhase(ctx context.Context, p Phase, c *Context, report output.Reporter, index, total int) (Result, bool) {
	res := Result{Name: p.Name()}
	start := time.Now()
	finishDuration := func() {
		if res.Duration == 0 {
			res.Duration = time.Since(start)
		}
	}

	if !p.Applies(c) {
		finishDuration()
		report.Debugf("phase %s: does not apply to this node, skipping", p.Name())
		return res, false
	}
	res.Applies = true

	done, checkErr := p.Check(ctx, c)
	switch {
	case checkErr != nil && !c.DryRun:
		res.Err = fmt.Errorf("check: %w", checkErr)
		finishDuration()
		return res, false
	case checkErr != nil:
		// dry-run 只做只读预览：检查失败通常是因为依赖尚未生成（例如
		// admin.conf 还没写），继续交给 DescribeDryRun 给出能给出的信息。
		report.Warnf("phase %s: read-only check failed: %v (continuing with preview)", p.Name(), checkErr)
	case done:
		res.Done = true
		finishDuration()
		if c.DryRun {
			// dry-run 不落 phase 记录：预览不是一次执行。
			report.Infof("phase %s: converged, nothing to do", p.Name())
			return res, false
		}
		report.Debugf("phase %s: already complete, skipping", p.Name())
		return res, true
	}
	if c.DryRun {
		finishDuration()
		report.Infof("phase %s: needs to run (dry-run, no changes)", p.Name())
		// Run 在 dry-run 下永远不会被调用，所以各 phase Run 内部的 c.DryRun
		// 分支都是死代码；需要具体预览的 phase 实现 DryRunDescriber。
		if d, ok := p.(DryRunDescriber); ok {
			lines, err := d.DescribeDryRun(ctx, c)
			if err != nil {
				report.Warnf("phase %s: dry-run preview failed: %v", p.Name(), err)
			}
			for _, line := range lines {
				report.Infof("  - %s", line)
			}
		}
		return res, false
	}

	finish := beginPhase(report, index, total, p.Name())
	res.Pending, res.Err = r.attempt(ctx, p, c)
	finish(res.Err)
	// 在这里固定时长，避免把随后的落状态/日志时间算进 phase。
	res.Duration = time.Since(start)
	return res, true
}

// beginPhase 优先用 Console 的 PhaseStep（绿色 [info] + 序号 + 成功结束行）；
// 对其他 Reporter 保持原有 Step("phase …") 行为，测试/自定义实现不受影响。
func beginPhase(report interface {
	Step(string) func(error)
}, index, total int, name string) func(error) {
	if r, ok := report.(interface {
		PhaseStep(index, total int, name string) func(error)
	}); ok {
		return r.PhaseStep(index, total, name)
	}
	return report.Step(fmt.Sprintf("phase %s", name))
}

// attempt 执行一个 phase，并在成功后确认变更真的生效。
// 返回 pending=true 表示 Run 已成功，但事后 Check 仍认为未收敛或检查出错。
func (r *Runner) attempt(ctx context.Context, p Phase, c *Context) (pending bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := p.Run(ctx, c); err != nil {
		return false, err
	}
	// 有些 phase（preflight）的 Check 故意恒为 false：它是每次都要重新执行的
	// 闸门，不是“未收敛”。这类 phase 不产生 Pending 警告。
	if ap, ok := p.(interface{ AlwaysPending() bool }); ok && ap.AlwaysPending() {
		return false, nil
	}
	// 执行成功后确认真的生效；Check 失败不影响成功判定，但必须显式记录。
	done, checkErr := p.Check(ctx, c)
	if checkErr != nil {
		c.Reporter().Warnf("phase %s: post-run check failed: %v", p.Name(), checkErr)
		return true, nil
	}
	if !done {
		if pa, ok := p.(PendingAcknowledger); ok && pa.PendingAcknowledged() {
			return true, nil
		}
		c.Reporter().Warnf("phase %s: not yet converged after run; the next repair will continue", p.Name())
		return true, nil
	}
	return false, nil
}

func (r *Runner) record(c *Context, scope string, res Result) error {
	if r.State == nil || scope == "" {
		return nil
	}
	return r.State.Record(scope, PhaseRecord{
		Name:        res.Name,
		Done:        res.Err == nil && res.Applies,
		AlreadyDone: res.Done,
		Error:       stringsx.ErrorString(res.Err),
		AppliedAt:   c.Clock(),
		Release:     c.Release,
	})
}
