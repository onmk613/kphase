package etcdbackup

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Store 抽象快照文件与元数据的落盘/读取。
// 快照可能有数 GiB，因此写入走流式回调而不是 []byte；生产实现用临时文件 +
// fsync + rename，也可以替换为内存实现。
type Store interface {
	// Exists 报告快照文件是否存在。
	Exists(file string) bool
	// Size 返回快照文件的字节数。
	Size(file string) (int64, error)
	// SHA256 返回快照文件整体的 "sha256:<hex>" 摘要。
	SHA256(file string) (string, error)
	// WriteSnapshot 把 write 产生的字节流原子写到 file。
	WriteSnapshot(file string, write func(io.Writer) error) error
	// WriteMeta 原子写出 <file>.meta.json。
	WriteMeta(file string, meta *Meta) error
	// ReadMeta 读取 <file>.meta.json；文件不存在返回 (nil, nil)。
	ReadMeta(file string) (*Meta, error)
}

// OSStore 是 Store 的生产实现。
//
// 快照与 meta 都以 0600 落盘：快照是集群全部数据的副本（含 Secret，即便
// 启用了 encryption-at-rest 也含加密后的全部对象），与 etcd 数据目录同级敏感。
// 原子写的仪式（同目录临时文件、fsync、rename、fsync 目录）复用 fsutil，
// 不在包内再拼一份。
type OSStore struct{}

// NewOSStore 返回生产 Store。
func NewOSStore() Store { return OSStore{} }

// Exists 实现 Store。
func (OSStore) Exists(file string) bool { return fsutil.IsRegularFile(file) }

// Size 实现 Store。
func (OSStore) Size(file string) (int64, error) {
	info, err := os.Stat(file)
	if err != nil {
		return 0, fmt.Errorf("failed to read size of snapshot %s: %w", file, err)
	}
	return info.Size(), nil
}

// SHA256 实现 Store。
func (OSStore) SHA256(file string) (string, error) {
	sum, err := fsutil.SHA256File(file)
	if err != nil {
		return "", fmt.Errorf("failed to compute sha256 of snapshot %s: %w", file, err)
	}
	return sum, nil
}

// WriteSnapshot 实现 Store。
func (OSStore) WriteSnapshot(file string, write func(io.Writer) error) error {
	if err := fsutil.WriteStreamingAtomic(file, 0o600, write); err != nil {
		return fmt.Errorf("failed to write snapshot %s: %w", file, err)
	}
	return nil
}

// WriteMeta 实现 Store。
func (OSStore) WriteMeta(file string, meta *Meta) error {
	data, err := MarshalMeta(meta)
	if err != nil {
		return err
	}
	path := MetaPath(file)
	if err := fsutil.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// ReadMeta 实现 Store。
func (OSStore) ReadMeta(file string) (*Meta, error) {
	path := MetaPath(file)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	m, err := ParseMeta(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}
