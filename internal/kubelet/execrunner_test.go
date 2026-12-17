package kubelet

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestExecRunnerIsUnsupportedOffLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("linux 上执行的是真实实现")
	}
	_, err := NewExecRunner().Run(context.Background(), "systemctl", "is-active", UnitName)
	if err == nil {
		t.Fatal("非 linux 平台必须明确报错")
	}
	if !strings.Contains(err.Error(), runtime.GOOS) || !strings.Contains(err.Error(), "linux") {
		t.Fatalf("错误信息应说明平台限制: %v", err)
	}
}
