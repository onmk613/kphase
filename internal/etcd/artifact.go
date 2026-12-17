package etcd

import (
	"os"
	"path/filepath"
	"strings"
)

// DataInitialized 报告本机 etcd 数据目录是否已经初始化（后端存储存在）。
// 与 etcd phase 的 dataInitialized 同口径：数据目录初始化之后 etcd 从 WAL/snapshot
// 恢复成员关系，不再读取 --initial-cluster* 这两个首次引导 flag。
func DataInitialized(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, "member", "snap", "db"))
	return err == nil
}

// stripFlagTokens 从一行里剔除以给定前缀开头的 flag token（容忍 token 外的引号），
// 其余 token 保持原顺序与间隔。
func stripFlagTokens(line string, prefixes ...string) string {
	tokens := strings.Fields(line)
	kept := tokens[:0]
	for _, tok := range tokens {
		bare := strings.TrimLeft(tok, "\"'")
		drop := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(bare, prefix) {
				drop = true
				break
			}
		}
		if !drop {
			kept = append(kept, tok)
		}
	}
	return strings.Join(kept, " ")
}

// ArtifactMatches 比较 live 与期望的 etcd.service 内容。
// initialized=true 时忽略 --initial-cluster 与 --initial-cluster-state：
// etcd 在 WAL 存在后不再使用它们，而它们的值会随成员变化（join 写入当时的真实
// 成员表，离线渲染写配置里的全量成员）。按 token 而不是按整行剔除：render 把每个
// flag 渲染成带引号的独立 token（"--initial-cluster=…"），多个 flag 也可能同行。
func ArtifactMatches(live, expected []byte, initialized bool) bool {
	normalize := func(data []byte) []string {
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if initialized {
				line = strings.TrimSpace(stripFlagTokens(line, "--initial-cluster=", "--initial-cluster-state="))
				if line == "" {
					continue
				}
			}
			out = append(out, line)
		}
		return out
	}
	a := normalize(live)
	b := normalize(expected)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
