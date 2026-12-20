package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// NodeConfigFileName 是本机节点身份在 store 目录中的文件名。
// 文件名固定，Dir 只决定目录。
const NodeConfigFileName = "node.yaml"

// Store 读写本机节点身份（/usr/local/kphase/node.yaml）。
// Dir 为空时使用 constants.KphaseDir。node.yaml 写入使用 0600 + 同目录原子
// rename；目录只在由本次 Save 创建时收紧为 0700，已存在的目录保持原权限
// （host-init 声明 /usr/local/kphase 为 0755，两边不能来回漂移）。
// 读取与写入都拒绝最终路径上的符号链接，避免权限被绕开。
type Store struct {
	// Dir 是存放 node.yaml 的目录。
	Dir string
}

// NewStore 返回以 dir 为根的 store；dir 为空表示默认的 /usr/local/kphase。
func NewStore(dir string) *Store { return &Store{Dir: dir} }

// dir 返回实际生效的目录。
func (s *Store) dir() string {
	if s == nil || s.Dir == "" {
		return constants.KphaseDir
	}
	return s.Dir
}

// FilePath 返回节点身份文件的路径。
func (s *Store) FilePath() string {
	return filepath.Join(s.dir(), NodeConfigFileName)
}

// Load 读取并解码本机节点身份。
// 文件不存在时返回 (nil, nil)，调用方据此判断“尚未安装”。
func (s *Store) Load() (*clusterconfig.NodeConfig, error) {
	path := s.FilePath()
	if link, err := isSymlink(path); err != nil {
		return nil, fmt.Errorf("failed to inspect local identity file %s: %w", path, err)
	} else if link {
		return nil, fmt.Errorf("local identity file %s is a symlink; refusing to read", path)
	}
	f, err := openNoFollow(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to open local identity file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat local identity file %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("local identity file %s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read local identity file %s: %w", path, err)
	}
	n, err := clusterconfig.LoadNodeConfig(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse local identity file %s: %w", path, err)
	}
	return n, nil
}

// Save 原子地写入节点身份：文件 0600、临时文件 + rename，保证任何时刻读者
// 看到的都是完整文件。
// 目录权限：只在目录由本次调用创建时设为 0700。已存在的目录不 chmod——
// host-init 以 0755 声明 /usr/local/kphase，无条件收紧到 0700 会与它来回漂移，
// 还会把用户自己的目录（--data-dir 指向的共享目录）改成 0700。
// 符号链接检查先于任何 chmod：不能沿着软链去改别处的目录权限。
func (s *Store) Save(n *clusterconfig.NodeConfig) error {
	if n == nil {
		return fmt.Errorf("node config is empty; refusing to write")
	}
	if strings.TrimSpace(n.NodeName) == "" {
		return fmt.Errorf("node config has no nodeName; refusing to write")
	}
	if n.HostName == "" {
		n.HostName = n.NodeName
	}
	dir := s.dir()
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
		// MkdirAll 受 umask 影响，创建后显式收紧（只对本次新建的目录）。
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("failed to set permissions on directory %s: %w", dir, err)
		}
	}
	di, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("failed to inspect directory %s: %w", dir, err)
	}
	if di.Mode()&fs.ModeSymlink != 0 || !di.IsDir() {
		return fmt.Errorf("%s is not a regular directory; refusing to write local identity", dir)
	}

	path := s.FilePath()
	if link, err := isSymlink(path); err != nil {
		return fmt.Errorf("failed to inspect local identity file %s: %w", path, err)
	} else if link {
		return fmt.Errorf("local identity file %s is a symlink; refusing to write", path)
	}

	data, err := clusterconfig.MarshalNodeConfig(n)
	if err != nil {
		return fmt.Errorf("failed to marshal local identity: %w", err)
	}

	if err := fsutil.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("failed to write local identity %s: %w", path, err)
	}
	return nil
}
