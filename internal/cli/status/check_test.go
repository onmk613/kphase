package status

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
)

// TestCheckFailsClosedWhenConfigUnreadable 固定 P1-11：展示模式可以缺配置，
// 但 --check 不能把“无法读取配置/身份/快照”当成健康。
func TestCheckFailsClosedWhenConfigUnreadable(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.ConfigPath = filepath.Join(opts.BasePaths.Root, "missing-cluster.yaml")
	store := &identity.Store{Dir: opts.BasePaths.Kphase()}
	if err := store.Save(&clusterconfig.NodeConfig{
		ClusterID: "cid-1", HostName: "m1", NodeName: "m1",
		Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster},
	}); err != nil {
		t.Fatal(err)
	}
	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	rep.Problems = rep.problems()
	joined := strings.Join(rep.Problems, "\n")
	for _, want := range []string{"failed to load cluster configuration", "desired snapshot is missing"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("--check 必须把无法验证的原因列为问题，缺少 %q：%v", want, rep.Problems)
		}
	}
}
