package hostinit

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
)

// sysModuleDir 是已加载（含内建）内核模块在 sysfs 中的目录前缀。
const sysModuleDir = "/sys/module/"

// VerifyWithJournal 是带 journal 的 Verify：hook 步骤只有在 journal 里有同一步骤、
// 且命令摘要与当前命令一致的记录时才算已执行（命令改了就要重跑）。
func VerifyWithJournal(ctx context.Context, journal *Journal, steps []Step, ap Applier, checkContent bool) (bool, error) {
	results, err := VerifyStepsWithJournal(ctx, journal, steps, ap, checkContent)
	if err != nil {
		return false, err
	}
	for _, r := range results {
		if !r.OK {
			return false, nil
		}
	}
	return true, nil
}

// StepVerify 是单个 host-init 步骤的只读校验结果。
type StepVerify struct {
	// Step 是被校验的步骤。
	Step Step
	// OK 表示该步骤已经符合期望。
	OK bool
}

// VerifyStepsWithJournal 是带 journal 的 VerifySteps。
func VerifyStepsWithJournal(ctx context.Context, journal *Journal, steps []Step, ap Applier, checkContent bool) ([]StepVerify, error) {
	return verifySteps(ctx, journal, steps, ap, checkContent, false)
}

// PendingSteps 返回 Apply 需要执行的步骤（步骤级 diff），判据与 VerifySteps 相同，
// 只有一点不同：读不到当前值的 sysctl 视为未在位——Check 对它放行是为了不在
// 内核不支持该参数的主机上永远报"未完成"，而 Apply 宁可多设置一次。
func PendingSteps(ctx context.Context, journal *Journal, steps []Step, ap Applier, checkContent bool) ([]Step, error) {
	results, err := verifySteps(ctx, journal, steps, ap, checkContent, true)
	if err != nil {
		return nil, err
	}
	var pending []Step
	for _, r := range results {
		if !r.OK {
			pending = append(pending, r.Step)
		}
	}
	return pending, nil
}

func verifySteps(ctx context.Context, journal *Journal, steps []Step, ap Applier, checkContent, forApply bool) ([]StepVerify, error) {
	out := make([]StepVerify, 0, len(steps))
	for _, st := range steps {
		ok, err := verifyStep(ctx, journal, st, ap, checkContent, forApply)
		if err != nil {
			return nil, err
		}
		out = append(out, StepVerify{Step: st, OK: ok})
	}
	return out, nil
}

// verifyStep 只读校验一个步骤；每类步骤都有可观测判据：
// file 比内容、dir 比存在与权限、sysctl 比当前值、module 看 /sys/module、
// hook 看 journal 里的命令摘要。
func verifyStep(ctx context.Context, journal *Journal, st Step, ap Applier, checkContent, forApply bool) (bool, error) {
	switch p := st.Payload.(type) {
	case DirPayload:
		return verifyDir(p, checkContent)
	case FilePayload:
		return verifyFile(ctx, p, ap, checkContent)
	case SysctlPayload:
		return verifySysctl(ctx, p, ap, forApply)
	case ModulePayload:
		return verifyModule(ctx, p, ap)
	case HookPayload:
		return verifyHook(journal, st, p), nil
	default:
		return false, nil
	}
}

// verifyDir 比较目录是否存在且权限位与计划一致（checkContent=false 时只看存在）。
func verifyDir(p DirPayload, checkContent bool) (bool, error) {
	if !checkContent {
		return true, nil
	}
	info, err := os.Stat(p.Path)
	if err != nil || !info.IsDir() {
		return false, nil
	}
	return info.Mode().Perm() == fileModeOr(p.Mode, 0o755).Perm(), nil
}

func verifyFile(ctx context.Context, p FilePayload, ap Applier, checkContent bool) (bool, error) {
	if !checkContent {
		return true, nil
	}
	want, err := renderFile(ctx, p, ap)
	if err != nil {
		return false, err
	}
	reader, ok := ap.(FileReader)
	if !ok {
		return true, nil
	}
	got, err := reader.ReadFile(ctx, p.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return string(got) == want.Content, nil
}

// verifySysctl 比较内核参数当前值。读不到当前值（参数不存在或没有 SysctlReader）
// 时：Check 视为通过（避免永远报未完成），Apply 的 diff 视为未在位（见 PendingSteps）。
func verifySysctl(ctx context.Context, p SysctlPayload, ap Applier, forApply bool) (bool, error) {
	got, ok := readSysctlValue(ctx, ap, p.Key)
	if !ok {
		return !forApply, nil
	}
	return normalizeSysctlValue(got) == normalizeSysctlValue(p.Value), nil
}

// verifyModule 判断模块是否已加载：优先用 Applier 的只读探测（可注入），
// 否则看 /sys/module/<name>（内建模块同样出现在这里）。
func verifyModule(ctx context.Context, p ModulePayload, ap Applier) (bool, error) {
	if probe, ok := ap.(ModuleProbe); ok {
		return probe.ModuleLoaded(ctx, p.Name)
	}
	return modulePresentInSysfs(p.Name)
}

// modulePresentInSysfs 报告 /sys/module/<name> 是否存在。
func modulePresentInSysfs(name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	clean := path.Clean(sysModuleDir + name)
	if !strings.HasPrefix(clean, sysModuleDir) {
		return false, nil
	}
	info, err := os.Stat(clean)
	if err != nil {
		return false, nil
	}
	return info.IsDir(), nil
}

// verifyHook 报告 hook 是否已按当前命令执行过：只看该步骤最新的一条 hook
// 记录，其摘要（After）必须等于当前命令的摘要。命令改了（A→B→A）、记录丢了
// 都算未执行；旧 journal 可能残留同一 StepID 的多条记录，不能任取一条命中。
// 没有 journal 就无从判断，按"未知即通过"处理（不制造假阳性）。
func verifyHook(journal *Journal, st Step, p HookPayload) bool {
	if journal == nil {
		return true
	}
	digest := hookDigest(p.Command)
	for i := len(journal.Entries) - 1; i >= 0; i-- {
		e := journal.Entries[i]
		if e.Kind == KindHook && e.StepID == st.ID {
			return e.After == digest
		}
	}
	return false
}

// normalizeSysctlValue 把 "1" 与 "1\n" 之类的写法归一化。
func normalizeSysctlValue(s string) string {
	return strings.TrimSpace(s)
}
