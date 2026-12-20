//go:build linux

package etcd

import (
	"fmt"
	"os"

	"github.com/onmk613/kphase/internal/safepath"
)

// OSFiles 用标准库操作本机文件（仅 linux 目标）。
type OSFiles struct{}

// PrepareDir 实现 LocalOps。
func (OSFiles) PrepareDir(path string, mode os.FileMode) error {
	return os.MkdirAll(path, mode)
}

// Exists 实现 LocalOps。
func (OSFiles) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// RemoveDir 实现 LocalOps：以 root 执行 RemoveAll 之前的最后一道防线是
// safepath.AssertRemovable（拒绝系统目录、层级过浅与含 ".." 的路径）。
func (OSFiles) RemoveDir(path string) error {
	if err := safepath.AssertRemovable(path); err != nil {
		return fmt.Errorf("refusing to remove etcd data directory %s: %w", path, err)
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("failed to remove etcd data directory %s: %w", path, err)
	}
	return nil
}

func defaultLocalOps() LocalOps { return OSFiles{} }
