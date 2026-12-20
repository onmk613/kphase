package hostinit

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrCommandNotFound 表示可执行文件不存在。
var ErrCommandNotFound = errors.New("hostinit: command not found")

// hookWaitDelay 是进程被杀后等待其 stdout/stderr 关闭的上限：
// 进程组已被 SIGKILL，管道里残留的子进程（若有）不应让 Run 永远阻塞。
const hookWaitDelay = 5 * time.Second

// ProcessGroupRunner 让每条命令运行在独立进程组里执行（hook 的 sh -c 常会派生
// 子进程），并在超时/取消时 kill(-pgid) 结束整棵进程树，而不是只杀掉 sh 留下孤儿。
// 它实现 execx.Runner；错误里保留合并后的输出，调用方不必再单独捕获 stderr。
//
// 之所以不放进 internal/execx：execx 的职责是"唯一宿主命令入口 + 非 linux 拒绝"，
// 这里只服务 hook 的进程组语义；若后续 execx 提供同类能力，应合并过去。
type ProcessGroupRunner struct{}

// Run 实现 execx.Runner。
func (ProcessGroupRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "" {
		return nil, errors.New("hostinit: command name is empty")
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = processGroupAttr()
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = hookWaitDelay
	out, err := cmd.CombinedOutput()
	if err != nil {
		if isNotFound(err) {
			return out, fmt.Errorf("%w: %s", ErrCommandNotFound, name)
		}
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return out, fmt.Errorf("running %s was canceled: %w (output: %s)",
				name, ctx.Err(), strings.TrimSpace(string(out)))
		}
		// 不把 args 拼进错误：hook 命令全文可能含凭据，调用方只展示预览。
		return out, fmt.Errorf("failed to run %s: %w (output: %s)",
			name, err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// isNotFound 报告错误是否为"可执行文件不存在"（os/exec 的哨兵，可穿透包装）。
func isNotFound(err error) bool { return errors.Is(err, exec.ErrNotFound) }
