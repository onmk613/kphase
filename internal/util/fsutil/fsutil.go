package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// WriteFileAtomic 原子地把 data 写入 path，并按需创建父目录。
// 临时文件与目标文件同目录，保证 rename 是同一文件系统内的原子操作；
// unit 文件、配置文件、kubeconfig 都依赖这一点。
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return WriteStreamingAtomic(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// WriteStreamingAtomic 原子地把流式内容写入 path：调用方通过 write 把内容写进
// 临时文件，本函数负责完整的“建目录→临时文件→fsync→close→rename”仪式与
// 失败清理。下载与打包这类“边产生边落盘”的场景用它，替代各包自拼的
// 三十行样板，行为差异（目录、mode）由参数表达。
func WriteStreamingAtomic(path string, mode os.FileMode, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".part*")
	if err != nil {
		return fmt.Errorf("create temporary file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		// 失败路径上清理临时文件；成功时它已经被 rename 掉了。
		if _, err := os.Stat(tmpName); err == nil {
			_ = os.Remove(tmpName)
		}
	}()
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpName, path, err)
	}
	return syncDir(dir)
}

// SyncDir 对目录执行 fsync，使 rename 在崩溃后仍然生效。
// 打开或同步失败会返回错误，调用方决定是否致命。
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// syncDir 是宽松版目录 fsync：打不开或同步失败都不当作致命问题
// （例如某些网络文件系统）。
func syncDir(dir string) error {
	_ = SyncDir(dir)
	return nil
}

// WriteFileIfChanged 仅在内容（或权限）不同时写入。
// 返回是否真的写入，便于调用方决定是否需要重启组件。
func WriteFileIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	existing, err := os.ReadFile(path)
	if err == nil {
		info, statErr := os.Stat(path)
		if statErr == nil && string(existing) == string(data) && info.Mode().Perm() == mode.Perm() {
			return false, nil
		}
	}
	if err := WriteFileAtomic(path, data, mode); err != nil {
		return false, err
	}
	return true, nil
}

// FileExists 报告路径是否存在且不是目录（FIFO/设备/软链也算）。
// 判断"普通文件"请用 IsRegularFile；以前两处语义混用，encryption 曾用它判断
// 配置文件存在后 ReadFile，对 FIFO 会永久阻塞。
func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// IsRegularFile 报告路径是否存在且是普通文件（不跟随软链）。
func IsRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// EnsureDir 创建目录（含父目录），并保证已存在目录的权限位等于 mode。
// os.MkdirAll 对已存在目录不改权限；host-init 声明 /etc/kubernetes/pki 为 0700，
// 但 fsutil.WriteStreamingAtomic 建出的父目录是 0755，两处必须能收敛到同一值。
func EnsureDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create directory %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	if info.Mode().Perm() != mode.Perm() {
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("chmod directory %s to %04o: %w", path, mode.Perm(), err)
		}
	}
	return nil
}

// SHA256File 返回文件的 "sha256:<hex>" 摘要。
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// SHA256Bytes 返回字节切片的 "sha256:<hex>" 摘要。
func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CopyFile 原子地把 src 复制到 dst，并保留文件权限。
func CopyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return WriteFileAtomic(dst, data, info.Mode().Perm())
}

// CopyFileStreaming 流式地把 src 复制到 dst 并设置 mode，按需创建父目录。
// 写入走 WriteStreamingAtomic（临时文件 + rename），大文件（containerd 这类
// 几十 MiB 的二进制）不需要整体读进内存。runtime 安装二进制与 release 打包
// 共用这一份“open→copy→chmod→close”实现。
func CopyFileStreaming(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()
	if err := WriteStreamingAtomic(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	}); err != nil {
		return err
	}
	return nil
}

// Backup 把文件复制到备份目录，并保留相对于根目录的布局。
// 变更前备份是 回滚的基础：备份只放在 /usr/local/kphase/backup，
// 绝不放回 manifests 目录（kubelet 会加载该目录下的一切）。
//
// 布局必须保留：certs.d/a.example/hosts.toml 与 certs.d/b.example/hosts.toml
// 是两个不同文件，早期按 basename 扁平化会让后者覆盖前者，回滚时把错误的
// 仓库凭据写回另一个路径。这里用去掉前导 "/" 的绝对路径做相对路径。
func Backup(src, backupRoot, timestamp string) (string, error) {
	info, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("backup: %s is a directory", src)
	}
	rel := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(src)), "/")
	if rel == "" || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("backup: %s is not an absolute path that can be backed up", src)
	}
	dst := filepath.Join(backupRoot, timestamp, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", fmt.Errorf("backup: create %s: %w", filepath.Dir(dst), err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	// 备份里可能有私钥/仓库凭据：目录 0700、文件保留原权限但去掉执行位。
	mode := info.Mode().Perm() &^ 0o111
	if mode == 0 {
		mode = 0o600
	}
	if err := WriteFileAtomic(dst, data, mode); err != nil {
		return "", err
	}
	return dst, nil
}

// FileContent 是 WriteFilesAtomic 的一个条目。
type FileContent struct {
	Data []byte
	Mode os.FileMode
}

// WriteFilesAtomic 把一组文件作为一个单元落盘：先把全部临时文件写好并 fsync，
// 再按路径顺序依次 rename。任何一个临时文件写失败时不触碰任何目标；
// rename 阶段一旦开始就无法整体撤回，失败时返回错误并列出已提交的文件。
//
// 证书 + 私钥、kubeconfig 的 cert/key 对都应走这里：逐文件 WriteFileAtomic
// 在第二个文件失败（磁盘满）时会留下"新证书 + 旧私钥"的半对状态。
func WriteFilesAtomic(files map[string]FileContent) error {
	if len(files) == 0 {
		return nil
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	type staged struct {
		tmp  string
		dest string
	}
	stagedFiles := make([]staged, 0, len(paths))
	cleanup := func() {
		for _, s := range stagedFiles {
			_ = os.Remove(s.tmp)
		}
	}
	for _, p := range paths {
		tmp, err := stageFile(p, files[p])
		if err != nil {
			cleanup()
			return err
		}
		stagedFiles = append(stagedFiles, staged{tmp: tmp, dest: p})
	}
	var committed []string
	for i, s := range stagedFiles {
		if err := os.Rename(s.tmp, s.dest); err != nil {
			// 已经 rename 成功的文件无法回滚；把当前及后续尚未提交的临时文件
			// 清掉，避免失败后留下 .part* 垃圾。
			for _, pending := range stagedFiles[i:] {
				_ = os.Remove(pending.tmp)
			}
			return fmt.Errorf("failed to commit %s (already committed: %v): %w", s.dest, committed, err)
		}
		committed = append(committed, s.dest)
		_ = syncDir(filepath.Dir(s.dest))
	}
	return nil
}

// stageFile 在目标同目录写出、设权限、fsync 并关闭一个临时文件，返回临时路径。
// 失败时临时文件已被清理。
func stageFile(path string, fc FileContent) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".part*")
	if err != nil {
		return "", fmt.Errorf("create temporary file in %s: %w", dir, err)
	}
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if _, err := tmp.Write(fc.Data); err != nil {
		return fail(fmt.Errorf("write %s: %w", tmp.Name(), err))
	}
	if err := tmp.Chmod(fc.Mode); err != nil {
		return fail(fmt.Errorf("chmod %s: %w", tmp.Name(), err))
	}
	if err := tmp.Sync(); err != nil {
		return fail(fmt.Errorf("sync %s: %w", tmp.Name(), err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	return tmp.Name(), nil
}

// DefaultBackupKeep 是时间戳备份目录的默认保留份数。
const DefaultBackupKeep = 10

// timestampDirPattern 匹配 Timestamp 生成的目录名。
var timestampDirPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)

// PruneTimestampedDirs 只保留最新的 keep 个 <root>/<timestamp> 备份目录。
// 非时间戳目录（用户自己放的）不碰；删除失败返回聚合错误，调用方通常只需告警。
func PruneTimestampedDirs(root string, keep int) error {
	if keep <= 0 {
		keep = DefaultBackupKeep
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && timestampDirPattern.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	var errs []error
	for _, name := range names[min(keep, len(names)):] {
		if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
			errs = append(errs, fmt.Errorf("failed to remove old backup %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// Timestamp 返回 kphase 备份时间戳格式（UTC、可排序）。
func Timestamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// RemoveIfExists 删除文件，忽略 "not exist" 错误。
func RemoveIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// EnsureTrailingNewline 保证字节切片以单个换行结尾（空切片变为 "\n"）。
// systemd 与 kubelet 对无收尾换行的配置会告警甚至拒绝；network、render
// 共用这一份检查，避免各内联一份。
func EnsureTrailingNewline(b []byte) []byte {
	if len(b) == 0 || b[len(b)-1] != '\n' {
		return append(b, '\n')
	}
	return b
}
