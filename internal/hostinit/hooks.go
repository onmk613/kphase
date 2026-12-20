package hostinit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// HookTimeout 限制单条 hook 的执行时间；hook 可能包含软件安装等慢操作。
// 这是 hook 超时的唯一来源：计划里的 HookPayload 步骤与 postRuntime/postInstall
// 钩子都经 runHook 走同一条路径，由它通过 ctx 传给 Applier.RunCommand。
const HookTimeout = 10 * time.Minute

// HookPreviewRunes 是 journal / 日志里保留的命令预览长度（字符）。
// 命令全文可能包含凭据（`export TOKEN=...; curl ...`），hostinit.json 又是
// 0600 的普通文件，会随 --purge/备份一起流动：只落摘要与前几个字符。
const HookPreviewRunes = 64

// hookDigest 返回 hook 命令的摘要（"sha256:<hex>"），作为 journal 的 After 值。
func hookDigest(command string) string {
	return fsutil.SHA256Bytes([]byte(command))
}

// hookPreview 返回命令的前 HookPreviewRunes 个字符，超长时以 … 结尾。
func hookPreview(command string) string {
	runes := []rune(strings.TrimSpace(command))
	if len(runes) <= HookPreviewRunes {
		return string(runes)
	}
	return string(runes[:HookPreviewRunes]) + "…"
}

// runHook 是执行一条 hook 的唯一路径（计划里的 HookPayload 步骤与
// postRuntime/postInstall 钩子都经这里）：独立超时、失败时带输出。
// 钩子失败必须让 phase 失败：静默吞掉会让"安装成功"与用户预期不一致。
func runHook(ctx context.Context, ap Applier, command string) error {
	hookCtx, cancel := context.WithTimeout(ctx, HookTimeout)
	defer cancel()
	if err := ap.RunCommand(hookCtx, "sh", "-c", command); err != nil {
		if errors.Is(hookCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("hook %s failed: timed out after %s: %w", hookPreview(command), HookTimeout, err)
		}
		return fmt.Errorf("hook %s failed: %w", hookPreview(command), err)
	}
	return nil
}

// RunHooks 用 `sh -c` 依次执行用户钩子（postRuntime / postInstall），空条目被忽略。
// 与计划里的 HookPayload 步骤走同一条执行路径（runHook）；它使用包内自带的
// HookApplier，因此不需要 phase/hostinit 的真实 Applier。
func RunHooks(ctx context.Context, hooks []string, report func(string, ...any)) error {
	return RunHooksWith(ctx, hooks, NewHookApplier(), report)
}

// RunHooksWith 用给定 Applier 执行钩子（显式注入或复用 phase/hostinit.Applier）。
func RunHooksWith(ctx context.Context, hooks []string, ap Applier, report func(string, ...any)) error {
	if ap == nil {
		return errors.New("hostinit: Applier is nil")
	}
	for i, hook := range hooks {
		command := strings.TrimSpace(hook)
		if command == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if report != nil {
			report("running hook %d: %s", i+1, hookPreview(command))
		}
		if err := runHook(ctx, ap, command); err != nil {
			return err
		}
	}
	return nil
}

// HookApplier 是 hostinit 包自带的 Applier：只会执行命令（RunCommand），
// 文件/sysctl/模块动作返回 ErrUnsupported。供没有 phase/hostinit.Applier
// 的调用方（postRuntime/postInstall 钩子）使用，保证钩子只有一套执行语义。
type HookApplier struct {
	// Runner 执行命令；nil 时用进程组运行器（超时结束整棵进程树）。
	Runner execx.Runner
}

// NewHookApplier 返回使用默认进程组运行器的 Applier。
func NewHookApplier() *HookApplier { return &HookApplier{} }

func (h *HookApplier) runner() execx.Runner {
	if h.Runner != nil {
		return h.Runner
	}
	return ProcessGroupRunner{}
}

// RunCommand 实现 Applier。
func (h *HookApplier) RunCommand(ctx context.Context, name string, args ...string) error {
	if name == "" {
		return fmt.Errorf("hostinit: command is empty")
	}
	// 输出已由 ProcessGroupRunner 并入错误；注入的 Runner 自行负责带上输出。
	// 这里不再把 args 拼进错误：hook 命令全文可能含凭据，只允许预览出现。
	_, err := h.runner().Run(ctx, name, args...)
	return err
}

func (h *HookApplier) WriteFile(context.Context, string, []byte, fs.FileMode) error {
	return ErrUnsupported
}
func (h *HookApplier) RemoveFile(context.Context, string) error     { return ErrUnsupported }
func (h *HookApplier) Sysctl(context.Context, string, string) error { return ErrUnsupported }
func (h *HookApplier) LoadModule(context.Context, string) error     { return ErrUnsupported }
