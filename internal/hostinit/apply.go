package hostinit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ApplyOptions 控制 Apply 的错误策略。
type ApplyOptions struct {
	// SkipKernelErrors 在 modprobe/sysctl 失败时只警告并继续。
	// 持久化文件（modules-load.d/sysctl.d）仍会写入，重启后会再次尝试。
	SkipKernelErrors bool
	// Warnf 接收被跳过的内核错误。
	Warnf func(format string, args ...any)
}

func (o ApplyOptions) warn(format string, args ...any) {
	if o.Warnf != nil {
		o.Warnf(format, args...)
	}
}

// plannedStep 是一个已经算好变更记录、尚未执行的步骤。
type plannedStep struct {
	step Step
	// run 执行动作。
	run func(context.Context) error
	// hookEntry 非 nil 表示这是 hook：成功后才记录，并在最后再 Save 一次。
	hookEntry *Entry
}

// ApplyWithOptions 按顺序执行计划，并按 opts 处理内核错误。
//
// 落盘节奏是崩溃安全的折中：先把每一步的变更前状态读出来、一次性写盘，
// 再执行动作——任何一步中途失败或进程被杀，已经读到的 Before 值都在磁盘上；
// 不再每步重写整个文件。hook 是唯一例外：它不可还原、没有只读判据，
// 记录就是"已执行"的凭据，所以只在成功后记录，并在结束时补一次 Save。
func ApplyWithOptions(ctx context.Context, steps []Step, ap Applier, journal *Journal, opts ApplyOptions) error {
	if ap == nil {
		return errors.New("hostinit: Applier is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	j := journal
	if j == nil {
		j = NewMemory()
	}
	planned := make([]plannedStep, 0, len(steps))
	for _, st := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		ps, err := planStep(ctx, st, ap, j, opts)
		if err != nil {
			return fmt.Errorf("hostinit: failed to prepare step %s (%s): %w", st.ID, st.Title, err)
		}
		planned = append(planned, ps)
	}
	if err := j.Save(); err != nil {
		return err
	}

	var appliedHooks []Entry
	for _, ps := range planned {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ps.run(ctx); err != nil {
			return fmt.Errorf("hostinit: failed to apply step %s (%s): %w", ps.step.ID, ps.step.Title, err)
		}
		if ps.hookEntry != nil {
			appliedHooks = append(appliedHooks, *ps.hookEntry)
		}
	}
	if len(appliedHooks) > 0 {
		for _, entry := range appliedHooks {
			if err := j.Record(entry); err != nil {
				return err
			}
		}
		return j.Save()
	}
	return nil
}

// ResetIncompleteError 汇总一次主机还原的未完成项。
// Failures 是真正“尝试还原但失败”的条目；NonRevertible 是设计上不可自动
// 还原（如加载模块、创建目录、执行 hook）的条目。调用方必须继续报告后者，
// 但不能把它们当成数据删除的安全阻断：否则每次正常安装后 reset --purge 都
// 会以“还原不完整”为由保留含 CA 私钥的备份。
type ResetIncompleteError struct {
	Failures      []string
	NonRevertible []string
}

// Error 保持与旧错误文本兼容，运维仍能看到完整的未还原项列表。
func (e *ResetIncompleteError) Error() string {
	if e == nil {
		return "hostinit: host-init revert incomplete"
	}
	var parts []string
	if len(e.Failures) > 0 {
		parts = append(parts, "failed to revert these changes: "+strings.Join(e.Failures, "; "))
	}
	if len(e.NonRevertible) > 0 {
		parts = append(parts, fmt.Sprintf("%d changes cannot be reverted automatically and need manual handling: %s",
			len(e.NonRevertible), strings.Join(e.NonRevertible, ", ")))
	}
	return "hostinit: host-init revert incomplete: " + strings.Join(parts, "; ")
}

// HasFailures 报告是否存在真正执行失败（而非设计上不可还原）的条目。
func (e *ResetIncompleteError) HasFailures() bool { return e != nil && len(e.Failures) > 0 }

// Reset 依据 journal 逆序还原主机变更。
// 无法自动还原的记录会被跳过，但一定会出现在返回的错误里（绝不静默丢弃）；
// 单条还原失败也会被收集进同一个错误，其余记录继续还原。
func Reset(ctx context.Context, journal *Journal, ap Applier) error {
	if journal == nil {
		return errors.New("hostinit: Journal is nil")
	}
	if ap == nil {
		return errors.New("hostinit: Applier is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var failures []string
	var skipped []string
	for _, entry := range slices.Backward(journal.Entries) {
		if !entry.Revertible {
			skipped = append(skipped, entry.Kind+" "+entry.Target)
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := revertEntry(ctx, entry, ap); err != nil {
			failures = append(failures, fmt.Sprintf("%s %s: %v", entry.Kind, entry.Target, err))
		}
	}
	if len(failures) > 0 || len(skipped) > 0 {
		return &ResetIncompleteError{Failures: failures, NonRevertible: skipped}
	}
	return nil
}

// planStep 派发单个步骤：读取变更前状态并写入 journal（只读主机），返回动作函数。
func planStep(ctx context.Context, st Step, ap Applier, j *Journal, opts ApplyOptions) (plannedStep, error) {
	switch p := st.Payload.(type) {
	case SysctlPayload:
		return planSysctl(ctx, st, p, ap, j, opts)
	case ModulePayload:
		return planModule(ctx, st, p, ap, j, opts)
	case FilePayload:
		return planFile(ctx, st, p, ap, j)
	case DirPayload:
		return planDir(ctx, st, p, ap, j)
	case HookPayload:
		return planHook(ctx, st, p, ap, j)
	default:
		return plannedStep{}, fmt.Errorf("unknown step payload type %T (kind=%q)", st.Payload, st.Kind)
	}
}

func planSysctl(ctx context.Context, st Step, p SysctlPayload, ap Applier, j *Journal, opts ApplyOptions) (plannedStep, error) {
	key, value := p.Key, p.Value
	before, known := readSysctlValue(ctx, ap, key)
	if err := j.Record(Entry{
		StepID: st.ID, Kind: KindSysctl, Target: key,
		Before: before, After: value, Revertible: known,
	}); err != nil {
		return plannedStep{}, err
	}
	return plannedStep{step: st, run: func(ctx context.Context) error {
		if err := ap.Sysctl(ctx, key, value); err != nil {
			if !opts.SkipKernelErrors {
				return err
			}
			opts.warn("failed to set kernel parameter %s=%s; skipping: %v", key, value, err)
		}
		return nil
	}}, nil
}

func planModule(_ context.Context, st Step, p ModulePayload, ap Applier, j *Journal, opts ApplyOptions) (plannedStep, error) {
	name := p.Name
	if err := j.Record(Entry{
		StepID: st.ID, Kind: KindModule, Target: name,
		Before: EntryAbsent, After: "loaded", Revertible: false,
	}); err != nil {
		return plannedStep{}, err
	}
	return plannedStep{step: st, run: func(ctx context.Context) error {
		if err := ap.LoadModule(ctx, name); err != nil {
			if !opts.SkipKernelErrors {
				return err
			}
			opts.warn("failed to load kernel module %s; skipping: %v", name, err)
		}
		return nil
	}}, nil
}

func planFile(ctx context.Context, st Step, p FilePayload, ap Applier, j *Journal) (plannedStep, error) {
	rendered, err := renderFile(ctx, p, ap)
	if err != nil {
		return plannedStep{}, err
	}
	if err := j.Record(Entry{
		StepID: st.ID, Kind: st.Kind, Target: p.Path,
		Before: rendered.Before, After: rendered.Content, Mode: rendered.Mode, Revertible: rendered.Revertible,
	}); err != nil {
		return plannedStep{}, err
	}
	mode := fileModeOr(p.Mode, defaultFileMode)
	return plannedStep{step: st, run: func(ctx context.Context) error {
		return ap.WriteFile(ctx, p.Path, []byte(rendered.Content), mode)
	}}, nil
}

func planDir(_ context.Context, st Step, p DirPayload, ap Applier, j *Journal) (plannedStep, error) {
	maker, ok := ap.(DirMaker)
	if !ok {
		return plannedStep{}, fmt.Errorf("%w: dir step requires the Applier to implement DirMaker", ErrUnsupported)
	}
	if err := j.Record(Entry{
		StepID: st.ID, Kind: KindDir, Target: p.Path,
		Before: EntryAbsent, After: "created", Revertible: false,
	}); err != nil {
		return plannedStep{}, err
	}
	mode := fileModeOr(p.Mode, 0o755)
	return plannedStep{step: st, run: func(ctx context.Context) error {
		return maker.MakeDir(ctx, p.Path, mode)
	}}, nil
}

// planHook 不在动作前记录：hook 不可还原，记录只是"已按这条命令执行过"的凭据
// （After 存命令摘要），失败时没有记录，Verify 下次会要求重跑。
func planHook(_ context.Context, st Step, p HookPayload, ap Applier, _ *Journal) (plannedStep, error) {
	entry := Entry{
		StepID: st.ID, Kind: KindHook, Target: hookPreview(p.Command),
		Before: EntryAbsent, After: hookDigest(p.Command), Revertible: false,
	}
	return plannedStep{step: st, hookEntry: &entry, run: func(ctx context.Context) error {
		return runHook(ctx, ap, p.Command)
	}}, nil
}

// revertEntry 依据一条记录还原单个变更。
// 文件按记录里的原权限写回（Mode 为 0 的旧记录退回 0644）。
func revertEntry(ctx context.Context, entry Entry, ap Applier) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch entry.Kind {
	case KindFile:
		if entry.Before == EntryAbsent {
			return ap.RemoveFile(ctx, entry.Target)
		}
		mode := entry.Mode.Perm()
		if mode == 0 {
			mode = defaultFileMode
		}
		return ap.WriteFile(ctx, entry.Target, []byte(entry.Before), mode)
	case KindSysctl:
		if entry.Before == EntryAbsent {
			return errors.New("the record has no pre-change sysctl value")
		}
		return ap.Sysctl(ctx, entry.Target, entry.Before)
	case KindModule, KindDir, KindHook:
		return fmt.Errorf("%s changes cannot be reverted automatically", entry.Kind)
	default:
		return fmt.Errorf("unknown change kind %q", entry.Kind)
	}
}
