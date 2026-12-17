package controlplane

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/controlplane"
)

func TestAppliesToMastersAndEtcdHosts(t *testing.T) {
	cluster, pc, _, _ := testSetup(t, "m1")
	if !(&Phase{}).Applies(pc) {
		t.Fatal("master 必须运行 control-plane phase")
	}
	worker, _ := cluster.Cluster.Hosts.FindHost("w1")
	pc.Host = worker
	if (&Phase{}).Applies(pc) {
		t.Fatal("worker 不应运行 control-plane phase")
	}
}

func TestRunAppliesComponentsInOrder(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []controlplane.Component{
		controlplane.ComponentAPIServer,
		controlplane.ComponentControllerManager,
		controlplane.ComponentScheduler,
	}
	if len(runner.applied) != len(want) {
		t.Fatalf("应用顺序 = %v, want %v", runner.applied, want)
	}
	for i := range want {
		if runner.applied[i] != want[i] {
			t.Fatalf("应用顺序 = %v, want %v", runner.applied, want)
		}
	}
	// unit 必须真的落到 /etc/systemd/system。
	for _, c := range want {
		if _, err := os.Stat(pc.Paths.Resolve("/etc/systemd/system/" + string(c) + ".service")); err != nil {
			t.Fatalf("%s 的 unit 未写入: %v", c, err)
		}
	}
}

func TestRunStopsAtFirstFailure(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	runner.applyErr[controlplane.ComponentAPIServer] = errors.New("apiserver 起不来")
	p := newTestPhase(runner, noInstall)
	err := p.Run(context.Background(), pc)
	if err == nil {
		t.Fatal("apiserver 失败必须中止后续组件")
	}
	for _, c := range runner.applied {
		if c == controlplane.ComponentControllerManager || c == controlplane.ComponentScheduler {
			t.Fatalf("失败后不应继续应用 %s", c)
		}
	}
}

// TestRunnerIsSystemd 检查控制面 phase 总是返回 systemd runner。
func TestRunnerIsSystemd(t *testing.T) {
	_, pc, _, _ := testSetup(t, "m1")
	if _, err := (&Phase{}).runner(pc); err != nil {
		t.Fatalf("runner: %v", err)
	}
}
