package status

import (
	"strings"
	"testing"
)

func TestReportProblems(t *testing.T) {
	ready := false
	active := true
	rep := &Report{Installed: true, NodeReady: &ready}
	rep.Problems = rep.problems()
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "not Ready") {
		t.Fatalf("NodeNotReady 应成为问题，got %v", rep.Problems)
	}

	rep = &Report{
		Installed:    true,
		DesiredDrift: []string{"x"},
		Pending:      []string{"kubelet"},
		Certs:        &CertView{Expired: 1},
		Units: []UnitView{
			{Unit: "kubelet.service", Required: true, Active: &active},
			{Unit: "kube-apiserver.service", Required: true},
			{Unit: "kphase-cert-renew.service", Result: "failed"},
		},
	}
	problems := rep.problems()
	for _, want := range []string{"drift", "pending restarts", "expired", "kube-apiserver", "timer last run failed"} {
		found := false
		for _, p := range problems {
			if strings.Contains(p, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("problems 缺少 %q：%v", want, problems)
		}
	}
}

func TestReportProblemsIncludesUnhealthyVIP(t *testing.T) {
	ready := false
	rep := &Report{Installed: true, VIPReady: &ready, VIPMessage: "connection refused"}
	problems := strings.Join(rep.problems(), "\n")
	if !strings.Contains(problems, "kube-vip VIP is not serving /readyz") || !strings.Contains(problems, "connection refused") {
		t.Fatalf("VIP 不健康必须进入 problems: %v", problems)
	}
	ready = true
	if problems := strings.Join(rep.problems(), "\n"); strings.Contains(problems, "kube-vip VIP") {
		t.Fatalf("VIP 健康时不应报问题: %v", problems)
	}
}
