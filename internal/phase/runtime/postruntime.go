package runtime

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// postRuntimeHookRecord 记录当前 postRuntime 钩子配置是否已成功执行。
// phase 被 Check 跳过时 Run 不会执行，因此必须用持久状态让失败/变更的钩子
// 在下次 repair 时重新进入 phase。
const postRuntimeHookRecord = "post-runtime-hooks.done"

// postRuntimeHooks 返回规范化后的非空 postRuntime 钩子，保持声明顺序。
func postRuntimeHooks(c *phase.Context) []string {
	if c == nil || c.Cluster == nil {
		return nil
	}
	out := make([]string, 0, len(c.Cluster.Node.Hooks.PostRuntime))
	for _, raw := range c.Cluster.Node.Hooks.PostRuntime {
		if command := strings.TrimSpace(raw); command != "" {
			out = append(out, command)
		}
	}
	return out
}

func postRuntimeHookPath(c *phase.Context) string {
	return filepath.Join(c.Paths.State(), postRuntimeHookRecord)
}

// postRuntimeHookDigest 把钩子列表映射为稳定摘要；命令变化必须触发重跑。
func postRuntimeHookDigest(hooks []string) string {
	return fsutil.SHA256Bytes([]byte(strings.Join(hooks, "\x00")))
}

func postRuntimeHooksDone(c *phase.Context, hooks []string) bool {
	data, err := os.ReadFile(postRuntimeHookPath(c))
	return err == nil && strings.TrimSpace(string(data)) == postRuntimeHookDigest(hooks)
}

func writePostRuntimeHookRecord(c *phase.Context, content string) error {
	return fsutil.WriteFileAtomic(postRuntimeHookPath(c), []byte(content+"\n"), 0o600)
}
