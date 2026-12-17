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
	return fmt.Errorf("当前平台不支持准备 etcd 数据目录（%s）：数据目录操作只在 linux 目标上生效", path)
}

// Exists 实现 LocalOps。
func (unsupportedLocalOps) Exists(string) bool { return false }

// RemoveDir 实现 LocalOps。
func (unsupportedLocalOps) RemoveDir(path string) error {
	return fmt.Errorf("当前平台不支持删除 etcd 数据目录（%s）：数据目录操作只在 linux 目标上生效", path)
}

func defaultLocalOps() LocalOps { return unsupportedLocalOps{} }
