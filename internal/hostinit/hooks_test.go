package hostinit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunHooks(t *testing.T) {
	if err := RunHooks(context.Background(), []string{"", "true"}, nil); err != nil {
		t.Fatalf("成功钩子: %v", err)
	}
	err := RunHooks(context.Background(), []string{"echo boom >&2; exit 7"}, nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("失败钩子应包含 stderr，got %v", err)
	}
	if err := RunHooks(context.Background(), []string{"true"}, nil); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal("空钩子列表不应执行任何命令")
	}
	if err := RunHooksWith(context.Background(), []string{"true"}, nil, nil); err == nil {
		t.Fatal("nil Applier 必须报错")
	}
}

// TestRunHooksReportsPreviewNotFullCommand 固定：日志与错误里只出现命令预览，
// 不出现命令全文里的凭据。
func TestRunHooksReportsPreviewNotFullCommand(t *testing.T) {
	const secret = "TOKEN=0123456789abcdef0123456789abcdef-secret"
	command := "echo " + strings.Repeat("padding ", 10) + "&& export " + secret + "; exit 1"
	var reports []string
	err := RunHooks(context.Background(), []string{command}, func(format string, args ...any) {
		reports = append(reports, strings.TrimSpace(format))
	})
	if err == nil {
		t.Fatal("失败钩子应返回错误")
	}
	for _, text := range append(reports, err.Error()) {
		if strings.Contains(text, secret) {
			t.Fatalf("输出泄露了命令全文：%s", text)
		}
	}
	if !strings.Contains(err.Error(), "…") {
		t.Fatalf("超长命令应以预览 + … 呈现：%v", err)
	}
}

// TestRunHookTimeoutKillsProcessGroup 固定进程组语义：hook 超时时整棵进程树被结束，
// 不留下继续改主机的孤儿进程（默认的 Process.Kill 只会杀掉最外层的 sh）。
func TestRunHookTimeoutKillsProcessGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "orphan-ran")
	// 子 shell 在后台 sleep 后落一个标记文件；外层 sh 只是 wait。
	command := "(sleep 1; touch " + marker + ") & wait"
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := runHook(ctx, NewHookApplier(), command)
	if err == nil {
		t.Fatal("超时后必须返回错误")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("应由 ctx 超时结束：%v（耗时 %s）", err, time.Since(start))
	}
	// 等过子 shell 原本的落盘时间，确认它没有活着。
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("超时后仍残留子进程完成了动作（%v）", err)
	}
}

// TestHookApplierRefusesFileActions 固定 HookApplier 只负责执行命令。
func TestHookApplierRefusesFileActions(t *testing.T) {
	ap := NewHookApplier()
	if err := ap.WriteFile(context.Background(), "/tmp/x", nil, 0o644); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := ap.RemoveFile(context.Background(), "/tmp/x"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("RemoveFile: %v", err)
	}
	if err := ap.Sysctl(context.Background(), "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Sysctl: %v", err)
	}
	if err := ap.LoadModule(context.Background(), "x"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("LoadModule: %v", err)
	}
	if err := ap.RunCommand(context.Background(), ""); err == nil {
		t.Fatal("空命令应报错")
	}
	if err := ap.RunCommand(context.Background(), "kphase-definitely-missing-binary"); !errors.Is(err, ErrCommandNotFound) {
		t.Fatalf("缺失命令应返回 ErrCommandNotFound：%v", err)
	}
}
