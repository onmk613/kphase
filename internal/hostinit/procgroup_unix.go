//go:build unix

package hostinit

import (
	"os/exec"
	"syscall"
)

// processGroupAttr 让命令运行在独立进程组（setpgid）。
func processGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup 向整个进程组发送 SIGKILL：hook 里的 sh 被 kill 后，
// 它派生的子进程会随进程组一起结束，不会残留成孤儿继续改主机。
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		// 进程已经退出（ESRCH）不是错误。
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	return nil
}
