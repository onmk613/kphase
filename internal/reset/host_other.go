//go:build !linux

package reset

import (
	"context"
	"fmt"
	"runtime"
)

// unsupportedHostFS 是 linux 之外的文件系统桩：所有会改主机的动作都明确报错，
// 因此在开发机上误执行 `kphase reset` 不会删除任何东西。
type unsupportedHostFS struct{}

// NewHostFS 在非 linux 平台上返回一个永远报错的文件系统端口。
func NewHostFS() HostFS { return unsupportedHostFS{} }

func errUnsupported(action string) error {
	return fmt.Errorf("on %s: cannot %s: reset only runs on linux nodes (this is a development/test host)", runtime.GOOS, action)
}

func (unsupportedHostFS) Exists(string) bool { return false }

func (unsupportedHostFS) CopyTree(context.Context, string, string) error {
	return errUnsupported("back up directories")
}

func (unsupportedHostFS) RemoveAll(context.Context, string) error {
	return errUnsupported("remove files")
}

func (unsupportedHostFS) ListMounts(context.Context, string) ([]string, error) {
	return nil, errUnsupported("list mount points")
}

func (unsupportedHostFS) Unmount(context.Context, string) error {
	return errUnsupported("unmount mount points")
}
