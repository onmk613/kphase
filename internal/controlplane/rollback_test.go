package controlplane

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestBinaryApplyRollsBackUnitOnUnhealthy(t *testing.T) {
	sys := &fakeSystemd{}
	r, paths := binaryRunner(t, sys, &fakeHealth{err: errors.New("一直起不来")})
	target := unitTarget(paths, ComponentAPIServer)

	// 旧 unit 先在位（模拟版本变更后的重启）。
	if err := os.MkdirAll(target[:strings.LastIndex(target, "/")], 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("[Service]\nExecStart=/usr/local/bin/kube-apiserver --old\n")
	if err := os.WriteFile(target, old, 0o644); err != nil {
		t.Fatal(err)
	}
	err := r.Apply(context.Background(), &RenderedSpec{Component: ComponentAPIServer, Unit: unitFor(ComponentAPIServer)})
	if err == nil {
		t.Fatal("健康检查失败必须返回错误")
	}
	if !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("错误信息应说明已回滚: %v", err)
	}
	restored, _ := os.ReadFile(target)
	if string(restored) != string(old) {
		t.Fatalf("unit 未回滚:\n%s", restored)
	}
	// 回滚后必须重新 daemon-reload 并重启回上一份可用产物。
	joined := strings.Join(sys.calls, "|")
	if !strings.Contains(joined, "restart kube-apiserver.service") {
		t.Fatalf("回滚后应重启: %v", sys.calls)
	}
}

func TestBinaryApplyStartFailureRollsBack(t *testing.T) {
	sys := &fakeSystemd{failOn: "restart kube-scheduler.service"}
	r, paths := binaryRunner(t, sys, &fakeHealth{})
	err := r.Apply(context.Background(), &RenderedSpec{Component: ComponentScheduler, Unit: unitFor(ComponentScheduler)})
	if err == nil {
		t.Fatal("启动失败必须报错")
	}
	// 新 unit（原本不存在）必须被清理，避免留一个坏 unit 在系统里。
	if _, statErr := os.Stat(unitTarget(paths, ComponentScheduler)); !os.IsNotExist(statErr) {
		t.Fatal("新建的 unit 在启动失败后应被清理")
	}
}
