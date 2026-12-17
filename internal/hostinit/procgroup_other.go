//go:build !unix

package hostinit

import (
	"os/exec"
	"syscall"
)

// processGroupAttr 在非 unix 平台返回 nil：没有进程组语义，按平台默认行为执行。
func processGroupAttr() *syscall.SysProcAttr { return nil }

// killProcessGroup 退化为只结束命令本身。
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
