package execx

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

// TestDefaultRunnerRejectsHostCommandsOffLinux 固定 execx 的平台契约：非 Linux
// 开发/测试主机上，生产执行器绝不真的去跑 systemctl 之类的宿主命令。
func TestDefaultRunnerRejectsHostCommandsOffLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("linux 上执行的是真实实现")
	}
	_, err := Default().Run(context.Background(), "systemctl", "is-active", "kubelet")
	if err == nil {
		t.Fatal("非 linux 平台必须明确报错")
	}
	if !strings.Contains(err.Error(), runtime.GOOS) || !strings.Contains(err.Error(), "linux") {
		t.Fatalf("错误信息应说明平台限制: %v", err)
	}
}
