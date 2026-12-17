package systemd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type recordingRunner struct {
	calls [][]string
	out   map[string]string
	err   map[string]error
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	full := append([]string{name}, args...)
	r.calls = append(r.calls, full)
	key := strings.Join(full, " ")
	return []byte(r.out[key]), r.err[key]
}

func (r *recordingRunner) called(want string) bool {
	for _, c := range r.calls {
		if strings.Join(c, " ") == want {
			return true
		}
	}
	return false
}

func TestUnitControllerEnableRestartStop(t *testing.T) {
	ctx := context.Background()
	run := &recordingRunner{
		out: map[string]string{"systemctl is-active kubelet.service": "active\n"},
		err: map[string]error{},
	}
	u := UnitController{Runner: run}
	if err := u.Enable(ctx, "kubelet.service"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if !run.called("systemctl daemon-reload") || !run.called("systemctl enable kubelet.service") {
		t.Fatalf("Enable 应先 daemon-reload 再 enable: %v", run.calls)
	}
	if err := u.Restart(ctx, "kubelet.service"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !run.called("systemctl restart kubelet.service") {
		t.Fatalf("缺少 restart: %v", run.calls)
	}
	if err := u.Stop(ctx, "kubelet.service"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !run.called("systemctl stop kubelet.service") {
		t.Fatalf("缺少 stop: %v", run.calls)
	}
}

func TestUnitControllerDryRunDoesNotExecute(t *testing.T) {
	run := &recordingRunner{out: map[string]string{}, err: map[string]error{}}
	u := UnitController{Runner: run, DryRun: true}
	ctx := context.Background()
	for _, fn := range []func() error{
		func() error { return u.Enable(ctx, "x.service") },
		func() error { return u.Restart(ctx, "x.service") },
		func() error { return u.Stop(ctx, "x.service") },
		func() error { return u.Disable(ctx, "x.service") },
	} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	if len(run.calls) != 0 {
		t.Fatalf("dry-run 不应执行命令: %v", run.calls)
	}
}

func TestUnitControllerErrorMentionsNextStep(t *testing.T) {
	run := &recordingRunner{
		out: map[string]string{},
		err: map[string]error{"systemctl restart kubelet.service": errors.New("unit not found")},
	}
	err := (UnitController{Runner: run}).Restart(context.Background(), "kubelet.service")
	if err == nil {
		t.Fatal("应当报错")
	}
	for _, want := range []string{"kubelet.service", "systemctl status", "journalctl"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误 %q 缺少操作指引 %q", err.Error(), want)
		}
	}
	if err := (UnitController{}).Restart(context.Background(), "x"); err == nil {
		t.Fatal("没有命令执行器时必须报错")
	}
}

// TestDisableSkipsMissingUnitByLoadState 固定"unit 不存在不是失败"的判据：
// 用 systemctl show -p LoadState 的 not-found 判断，不依赖 systemctl disable
// 的英文输出；Disable 本身不应被调用。
func TestDisableSkipsMissingUnitByLoadState(t *testing.T) {
	run := &recordingRunner{
		out: map[string]string{"systemctl show etcd.service --no-page -p LoadState": "LoadState=not-found\n"},
		err: map[string]error{},
	}
	u := UnitController{Runner: run}
	if err := u.Disable(context.Background(), "etcd.service"); err != nil {
		t.Fatalf("不存在的 unit 应跳过禁用: %v", err)
	}
	if run.called("systemctl disable etcd.service") {
		t.Fatalf("LoadState=not-found 时不应执行 disable: %v", run.calls)
	}

	// LoadState 查询失败时照常 disable；disable 失败原样报错，不做文本匹配。
	run = &recordingRunner{
		out: map[string]string{},
		err: map[string]error{
			"systemctl show kubelet.service --no-page -p LoadState": errors.New("bus error"),
			"systemctl disable kubelet.service":                     errors.New("Unit kubelet.service does not exist"),
		},
	}
	if err := (UnitController{Runner: run}).Disable(context.Background(), "kubelet.service"); err == nil {
		t.Fatal("disable 失败必须返回错误（不再按英文文本吞掉）")
	}
	if !run.called("systemctl disable kubelet.service") {
		t.Fatalf("LoadState 查询失败后应照常执行 disable: %v", run.calls)
	}
}

// TestDisableRunsWhenUnitLoaded 确认正常 unit 会被 disable。
func TestDisableRunsWhenUnitLoaded(t *testing.T) {
	run := &recordingRunner{
		out: map[string]string{"systemctl show kubelet.service --no-page -p LoadState": "LoadState=loaded\n"},
		err: map[string]error{},
	}
	if err := (UnitController{Runner: run}).Disable(context.Background(), "kubelet.service"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if !run.called("systemctl disable kubelet.service") {
		t.Fatalf("已加载的 unit 应执行 disable: %v", run.calls)
	}
}

// deadlineRunner 记录调用时 ctx 是否带有 deadline。
type deadlineRunner struct{ hasDeadline bool }

func (d *deadlineRunner) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	_, d.hasDeadline = ctx.Deadline()
	return []byte("active\n"), nil
}

// TestUnitControllerTimeoutAppliesToStateQueries 固定 UnitController 与 Manager
// 共用同一份超时：状态查询也受 Timeout 限制，而不是只有动作才限时。
func TestUnitControllerTimeoutAppliesToStateQueries(t *testing.T) {
	bound := &deadlineRunner{}
	u := UnitController{Runner: bound, Timeout: time.Second}
	if _, err := u.IsActive(context.Background(), "kubelet.service"); err != nil {
		t.Fatalf("IsActive: %v", err)
	}
	if !bound.hasDeadline {
		t.Fatal("Timeout > 0 时状态查询必须带 deadline")
	}
	unbound := &deadlineRunner{}
	if _, err := (UnitController{Runner: unbound}).IsActive(context.Background(), "kubelet.service"); err != nil {
		t.Fatalf("IsActive: %v", err)
	}
	if unbound.hasDeadline {
		t.Fatal("Timeout = 0 表示不额外限时")
	}
}

func TestShowParsesProperties(t *testing.T) {
	key := "systemctl show kphase-cert-renew.service --no-page -p Result -p ExecMainStatus"
	r := &recordingRunner{out: map[string]string{key: "Result=failed\nExecMainStatus=1\n"}}
	got, err := Show(context.Background(), r, "kphase-cert-renew.service", "Result", "ExecMainStatus")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if got["Result"] != "failed" || got["ExecMainStatus"] != "1" {
		t.Fatalf("Show = %+v", got)
	}
}
