package etcdbackup

import (
	"context"
	"fmt"
	"os"

	"github.com/onmk613/kphase/internal/execx"
)

// FileSystem 是恢复流程需要的本机文件操作。
// 只抽象“改数据目录”这一件事：恢复靠 os.Rename 把旧目录整体挪开（不复制、
// 不删除），失败时再 Rename 回去；内存实现可以完全不碰真实 /var/lib/etcd。
type FileSystem interface {
	// Stat 返回路径属性；不存在时返回包装了 os.ErrNotExist 的错误。
	Stat(path string) (os.FileInfo, error)
	// Rename 原子地把 oldpath 改名为 newpath（同一文件系统内）。
	Rename(oldpath, newpath string) error
	// Chmod 修改目录权限。
	Chmod(path string, mode os.FileMode) error
}

// OSFileSystem 是 FileSystem 的生产实现（标准库）。
type OSFileSystem struct{}

// NewOSFileSystem 返回生产 FileSystem。
func NewOSFileSystem() FileSystem { return OSFileSystem{} }

// Stat 实现 FileSystem。
func (OSFileSystem) Stat(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("failed to access %s: %w", path, err)
	}
	return info, nil
}

// Rename 实现 FileSystem。
func (OSFileSystem) Rename(oldpath, newpath string) error {
	if err := os.Rename(oldpath, newpath); err != nil {
		return fmt.Errorf("failed to rename %s to %s: %w", oldpath, newpath, err)
	}
	return nil
}

// Chmod 实现 FileSystem。
func (OSFileSystem) Chmod(path string, mode os.FileMode) error {
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("failed to set permissions on %s to %04o: %w", path, mode, err)
	}
	return nil
}

// ServiceManager 是 restore 需要的 systemctl 原语（systemd.Manager 满足它）。
// 不复用 systemd.Actioner：恢复只需要 Action/IsActive，接口越窄实现越简单。
type ServiceManager interface {
	// Action 对 unit 执行 start|stop 等动作。
	Action(ctx context.Context, unit, action string) error
	// IsActive 报告 unit 当前是否 active。
	IsActive(ctx context.Context, unit string) (bool, error)
}

// Runner 是执行宿主机命令的注入缝（与 execx.Runner 同形，便于直接传 execx.Default）。
type Runner = execx.Runner
