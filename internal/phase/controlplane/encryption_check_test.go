package controlplane

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

// TestCheckDetectsUnusableEncryptionConfig 固定：控制面 Check 不能只看静态加密
// 配置文件是否存在。内容损坏或权限过宽时必须返回未收敛，让 Run 走
// EnsureConfig 报出可操作的 fail-closed 错误，而不是假绿到 apiserver 下次重启。
func TestCheckDetectsUnusableEncryptionConfig(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(t *testing.T, path string)
		wantErrSub string
	}{
		{
			name: "corrupt content",
			mutate: func(t *testing.T, path string) {
				if err := os.WriteFile(path, []byte("this: is: not: valid"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErrSub: "unusable",
		},
		{
			name: "insecure permissions",
			mutate: func(t *testing.T, path string) {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErrSub: "0600",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, pc, _, runner := testSetup(t, "m1")
			p := newTestPhase(runner, noInstall)
			ctx := context.Background()
			if err := p.Run(ctx, pc); err != nil {
				t.Fatalf("baseline Run: %v", err)
			}
			if done, err := p.Check(ctx, pc); err != nil || !done {
				t.Fatalf("baseline Check = (%v, %v), want (true, nil)", done, err)
			}

			path := pc.Paths.EncryptionConfig() + "/" + constants.EncryptionConfigName
			tc.mutate(t, path)
			broken, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			done, err := p.Check(ctx, pc)
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if done {
				t.Fatal("损坏或权限错误的静态加密配置必须让 Check 返回未收敛")
			}
			if err := p.Run(ctx, pc); err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("Run 应通过 EnsureConfig 报出包含 %q 的 fail-closed 错误，实际 %v", tc.wantErrSub, err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(broken) {
				t.Fatal("EnsureConfig 失败时不得覆盖原静态加密配置")
			}
		})
	}
}
