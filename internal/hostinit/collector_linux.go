//go:build linux

package hostinit

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Run 执行命令并返回合并后的输出。
func (osCollector) Run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("failed to run %s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}
