package reset

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/output"
)

// ctrBinary 是 containerd 自带的客户端。
const ctrBinary = "ctr"

// k8sNamespace 是 CRI 在 containerd 中使用的 namespace。
const k8sNamespace = "k8s.io"

// podStopper 通过 ctr 停止并删除 k8s.io namespace 下的全部容器。
// kubelet 已经先停了，因此这里处理的是仍在运行的节点级静态 Pod（local-proxy）
// 以及 kubelet 停止前调度上来的 Pod。
type podStopper struct {
	// Runner 执行 ctr；为 nil 时返回错误。
	Runner execx.Runner
	// Report 接收进度消息。
	Report output.Reporter
}

func (p podStopper) reporter() output.Reporter {
	if p.Report == nil {
		return output.Discard()
	}
	return p.Report
}

// args 为一条 ctr 子命令拼出参数：namespace 固定为 k8s.io。
func (p podStopper) args(sub ...string) []string {
	args := []string{"-n", k8sNamespace}
	return append(args, sub...)
}

func (p podStopper) commandLine(sub ...string) string {
	return strings.TrimSpace(ctrBinary + " " + strings.Join(p.args(sub...), " "))
}

// List 返回 k8s.io namespace 下全部容器 task ID。
func (p podStopper) List(ctx context.Context) ([]string, error) {
	if p.Runner == nil {
		return nil, fmt.Errorf("ctr is unavailable: no command runner configured")
	}
	out, err := p.Runner.Run(ctx, ctrBinary, p.args("tasks", "list", "-q")...)
	if err != nil {
		return nil, fmt.Errorf("failed to run %s: %w; verify that containerd is running and ctr is available",
			p.commandLine("tasks", "list", "-q"), err)
	}
	var ids []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if id := strings.TrimSpace(line); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// StopAll 停止并删除全部容器，返回实际处理的容器数量。
// 单个容器失败不会中断其余容器：错误在最后汇总返回。
func (p podStopper) StopAll(ctx context.Context) (int, error) {
	ids, err := p.List(ctx)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		p.reporter().Infof("no running containers (none were running)")
		return 0, nil
	}
	p.reporter().Infof("found %d running containers; stopping them", len(ids))
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, err := p.Runner.Run(ctx, ctrBinary, p.args("tasks", "kill", "-s", "SIGKILL", id)...); err != nil {
			errs = append(errs, fmt.Errorf("failed to stop container %s: %w", id, err))
			continue
		}
		if _, err := p.Runner.Run(ctx, ctrBinary, p.args("tasks", "delete", "-f", id)...); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete container %s: %w", id, err))
			continue
		}
		p.reporter().Infof("stopped and deleted container %s", id)
	}
	return len(ids), errors.Join(errs...)
}
