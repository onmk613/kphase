package etcdhealth

import (
	"context"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/etcd"
)

// TestRunRequiresQuorumNotAllEndpoints：external etcd 只要求法定数量可达。
func TestRunRequiresQuorumNotAllEndpoints(t *testing.T) {
	cases := []struct {
		name    string
		healths []etcd.MemberHealth
		wantErr string
	}{
		{"三节点挂一个仍可用", endpoints(3, "https://10.0.0.2:2379"), ""},
		{"三节点挂两个失去法定数量", endpoints(3, "https://10.0.0.2:2379", "https://10.0.0.3:2379"), "quorum is 2"},
		{"单节点不可达", endpoints(1, "https://10.0.0.1:2379"), "quorum is 1"},
		{"两节点挂一个（偶数需要全部）", endpoints(2, "https://10.0.0.1:2379"), "quorum is 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := &healthAPI{healths: tc.healths}
			err := checkHealth(context.Background(), testContext(t, true), api)
			if !api.closed {
				t.Fatal("健康检查用的客户端必须 Close")
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v，应包含 %q", err, tc.wantErr)
			}
		})
	}
}
