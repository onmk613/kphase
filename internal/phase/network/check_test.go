package network_test

import (
	"context"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
	networkphase "github.com/onmk613/kphase/internal/phase/network"
)

// TestCheckUsesInjectedChecker 断言 Check 通过注入的探针判定。
func TestCheckUsesInjectedChecker(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "w1")
	checker := &fakeChecker{healthOK: true}
	p := &networkphase.Phase{Client: fake.NewSimpleClientset(), Checker: checker}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Error("健康检查通过时 Check 应当返回 true")
	}
	if len(checker.healths) == 0 {
		t.Error("Check 应当探测网络组件的健康端点")
	}
	// network phase 只探测 kube-router。
	ports := map[string]bool{}
	for _, h := range checker.healths {
		ports[h.Address] = true
	}
	if !ports["127.0.0.1:20244"] {
		t.Errorf("健康端点应包含 kube-router 的 20244：%v", ports)
	}

	checker.healthOK = false
	if done, err := p.Check(context.Background(), c); err != nil || done {
		t.Errorf("健康检查失败时 Check 应当返回 false，实际 done=%v err=%v", done, err)
	}
}

// TestRunWaitsForReadyWhenEnabled 断言 WaitForReady 只在开启时探测健康。
func TestRunWaitsForReadyWhenEnabled(t *testing.T) {
	c := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	checker := &fakeChecker{}
	p := &networkphase.Phase{
		Client:       fake.NewSimpleClientset(),
		Checker:      checker,
		WaitForReady: true,
		WaitKnobs:    phase.WaitKnobs{Timeout: 5 * time.Millisecond, Interval: time.Millisecond},
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(checker.healths) == 0 {
		t.Fatal("开启 WaitForReady 时应等待本机网络组件健康")
	}
	if !p.PendingAcknowledged() {
		t.Fatal("等待超时后应标记已解释未收敛原因")
	}

	skipCtx := testPhaseContext(t, clusterDoc(clusterconfig.PluginKubeRouter), "m1")
	skipChecker := &fakeChecker{}
	p2 := &networkphase.Phase{
		Client:    fake.NewSimpleClientset(),
		Checker:   skipChecker,
		WaitKnobs: phase.WaitKnobs{Timeout: 5 * time.Millisecond, Interval: time.Millisecond},
	}
	if err := p2.Run(context.Background(), skipCtx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(skipChecker.healths) != 0 {
		t.Fatal("未开启 WaitForReady 时不应探测")
	}
	if p2.PendingAcknowledged() {
		t.Fatal("未开启 WaitForReady 时不应标记未收敛原因")
	}
}
