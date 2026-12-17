package clusterinit

import (
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
)

// TestSuperAdminClientUsesSuperAdminConf 覆盖真机踩到的坑：cluster-init 的
// 引导写入（命名空间、RBAC、ConfigMap）必须用 super-admin.conf（O=system:masters）。
// admin.conf 的身份是 kphase-admin，它的 kphase:cluster-admins → cluster-admin 绑定
// 正是本 phase 创建的，用 admin.conf 第一步就 403。
func TestSuperAdminClientUsesSuperAdminConf(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	if err := os.MkdirAll(paths.Kubernetes(), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := `apiVersion: v1
kind: Config
clusters:
  - name: c
    cluster: { server: "https://127.0.0.1:6443", insecure-skip-tls-verify: true }
contexts:
  - name: ctx
    context: { cluster: c, user: u }
current-context: ctx
users:
  - name: u
    user: { token: test }
`
	if err := os.WriteFile(paths.KubeconfigPath(constants.SuperAdminKubeconfigName), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cli, err := superAdminClient(&phase.Context{Paths: paths})
	if err != nil {
		t.Fatalf("superAdminClient: %v", err)
	}
	if cli == nil {
		t.Fatal("存在 super-admin.conf 时必须返回 system:masters 客户端")
	}

	// 文件不存在时返回 (nil, nil)：调用方回退到 phase 上下文的客户端。
	cli2, err := superAdminClient(&phase.Context{Paths: constants.Paths{Root: t.TempDir()}})
	if err != nil || cli2 != nil {
		t.Fatalf("没有 super-admin.conf 时应回退，实际 cli=%v err=%v", cli2, err)
	}
}
