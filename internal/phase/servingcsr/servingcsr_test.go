package servingcsr

import (
	"context"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// fakeNodeClient 模拟 admin.conf 对全集群 serving CSR 的审批。
type fakeNodeClient struct {
	pending      int
	approved     int
	rejected     []string
	approveCalls int
}

func (f *fakeNodeClient) NodeReady(context.Context, string) (bool, error) {
	return false, nil
}

func (f *fakeNodeClient) PendingServingCSRs(context.Context) (int, error) {
	return f.pending, nil
}

func (f *fakeNodeClient) ApproveServingCSRs(context.Context) (int, []string, error) {
	f.approveCalls++
	if f.approved > f.pending {
		f.approved = f.pending
	}
	f.pending -= f.approved
	return f.approved, append([]string(nil), f.rejected...), nil
}

func TestAppliesOnlyToPureControlPlaneMasters(t *testing.T) {
	cases := []struct {
		name  string
		roles []clusterconfig.Role
		want  bool
	}{
		{"pure master", []clusterconfig.Role{clusterconfig.RoleMaster}, true},
		{"hybrid master", []clusterconfig.Role{clusterconfig.RoleMaster, clusterconfig.RoleWorker}, false},
		{"worker", []clusterconfig.Role{clusterconfig.RoleWorker}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &phase.Context{Host: &clusterconfig.Host{Name: "h", Roles: tc.roles}}
			if got := (&Phase{}).Applies(c); got != tc.want {
				t.Fatalf("Applies() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPureMasterApprovesPendingServingCSRs(t *testing.T) {
	nc := &fakeNodeClient{pending: 2, approved: 2}
	p := &Phase{NodeClient: nc}
	c := &phase.Context{
		Host:   &clusterconfig.Host{Name: "m1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		Report: output.Discard(),
	}
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("存在待审批 serving CSR 时 Check 应为 false")
	}
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if nc.approveCalls != 1 {
		t.Fatalf("ApproveServingCSRs 调用次数 = %d, want 1", nc.approveCalls)
	}
	done, err = p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check after Run: %v", err)
	}
	if !done {
		t.Fatal("审批完成后 Check 应为 true")
	}
}
