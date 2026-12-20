//go:build !linux

package etcd

import (
	"fmt"
	"os"
)

// unsupportedLocalOps 在非 linux 平台拒绝改本机文件。
// 全部注入 fake，因此这里的报错不会影响 darwin 上的 go test；
// 它只是保证“在开发机上误执行真实操作”会立刻失败。
type unsupportedLocalOps struct{}

// PrepareDir 实现 LocalOps。
func (unsupportedLocalOps) PrepareDir(path string, _ os.FileMode) error {
	return fmt.Errorf("this platform does not support preparing the etcd data directory (%s): data directory operations only work on linux targets", path)
}

// Exists 实现 LocalOps。
func (unsupportedLocalOps) Exists(string) bool { return false }

// RemoveDir 实现 LocalOps。
func (unsupportedLocalOps) RemoveDir(path string) error {
	return fmt.Errorf("this platform does not support removing the etcd data directory (%s): data directory operations only work on linux targets", path)
}

func defaultLocalOps() LocalOps { return unsupportedLocalOps{} }
