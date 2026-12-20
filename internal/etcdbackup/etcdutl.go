package etcdbackup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/jsonx"
)

// EtcdUtlBinary 是 etcdutl 的可执行文件名。
const EtcdUtlBinary = "etcdutl"

// ErrEtcdUtlNotFound 表示本机找不到 etcdutl。
// 单独成哨兵：CLI 用 errors.Is 把“工具缺失”与“快照损坏”区分开——前者提示
// bundle load，后者提示重新快照，两者的下一步完全不同。
var ErrEtcdUtlNotFound = errors.New("etcdutl not found")

// ResolveEtcdUtl 定位 etcdutl：优先物料安装目录 <binDir>/etcdutl，其次 PATH。
// etcdutl 由 BOM 的 etcd 组件随 bundle load 安装到 /usr/local/bin，所以正常
// 节点上一定找得到；找不到几乎总是物料没导入。
func ResolveEtcdUtl(binDir string) (string, error) {
	if binDir != "" {
		p := filepath.Join(binDir, EtcdUtlBinary)
		if isExecutableFile(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath(EtcdUtlBinary); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("%w (searched %s and PATH): run kphase bundle load to import the offline artifacts (the etcd component provides etcd/etcdctl/etcdutl), then retry",
		ErrEtcdUtlNotFound, binDir)
}

// isExecutableFile 报告路径是否是可执行的普通文件。
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}

// SnapshotStatus 与 `etcdutl snapshot status -w json` 的输出字段一一对应。
// --output json 时原样透出：字段名与类型保持一致，便于与 etcd 文档对照。
type SnapshotStatus struct {
	// Hash 是 etcdutl 对全部键值计算的 CRC32（表格里按十六进制展示）。
	Hash uint32 `json:"hash"`
	// Revision 是快照包含的最新 revision。
	Revision int64 `json:"revision"`
	// TotalKey 是快照里的键数量。
	TotalKey int `json:"totalKey"`
	// TotalSize 是 bolt 数据库的逻辑大小。
	TotalSize int64 `json:"totalSize"`
	// Version 是快照的存储版本（< v3.6 的快照为空）。
	Version string `json:"version"`
}

// HashHex 返回 crc32 的十六进制表示（与 etcdutl 表格一致）。
func (s SnapshotStatus) HashHex() string { return fmt.Sprintf("%x", s.Hash) }

// EtcdUtl 封装 etcdutl 的快照子命令；Runner 与路径都可注入，不执行真实进程。
type EtcdUtl struct {
	// Path 是 etcdutl 可执行文件路径。
	Path string
	// Runner 执行命令；nil 时用 execx.Default()。
	Runner Runner
}

// runner 返回生效的执行器。
func (u EtcdUtl) runner() Runner {
	if u.Runner != nil {
		return u.Runner
	}
	return defaultRunner()
}

// Status 执行 `etcdutl snapshot status <file> -w json`。
// status 自身会做 bolt 页完整性检查并计算 crc32，是 etcd 官方“快照能否读取”的
// 判据；解析失败或命令非零都视为快照不可信。
func (u EtcdUtl) Status(ctx context.Context, file string) (SnapshotStatus, error) {
	out, err := u.runner().Run(ctx, u.Path, "snapshot", "status", file, "-w", "json")
	if err != nil {
		return SnapshotStatus{}, fmt.Errorf("etcdutl snapshot status %s failed: %w (output: %s); the snapshot may be corrupt or not an etcd snapshot",
			file, err, strings.TrimSpace(string(out)))
	}
	return parseStatusJSON(out)
}

// Verify 执行 `etcdutl snapshot verify <file>`（若该版本 etcdutl 提供）。
// 返回 supported=false 表示没有这个子命令（v3.7.2 即如此）：这不是错误，
// 调用方只做 status 校验并给出提示；真正的校验失败才返回 error。
func (u EtcdUtl) Verify(ctx context.Context, file string) (supported bool, err error) {
	out, err := u.runner().Run(ctx, u.Path, "snapshot", "verify", file)
	if err == nil {
		return true, nil
	}
	if isUnknownCommand(out, err) {
		return false, nil
	}
	return true, fmt.Errorf("etcdutl snapshot verify %s failed: %w (output: %s)", file, err, strings.TrimSpace(string(out)))
}

// RestoreArgs 是 etcdutl snapshot restore 需要的参数。
type RestoreArgs struct {
	// File 是快照路径。
	File string
	// DataDir 是目标数据目录（必须不存在或为空）。
	DataDir string
	// Name 是本机成员名（必须与 unit 的 --name 一致）。
	Name string
	// InitialCluster 是 name=peerURL 列表（全部成员）。
	InitialCluster string
	// PeerURLs 是本机对外 peer URL（逗号分隔）。
	PeerURLs string
}

// Restore 执行 `etcdutl snapshot restore`。
// --initial-cluster 与 --initial-advertise-peer-urls 必须显式给出：etcdutl 的
// 默认值是 default=http://localhost:2380，与 --name 不一致时 VerifyBootstrap 直接
// 失败；多成员时还要列出全部成员，恢复出的 WAL 才知道其余 peer——每个成员必须
// 用同一份快照恢复，cluster ID 才一致。
func (u EtcdUtl) Restore(ctx context.Context, args RestoreArgs) error {
	out, err := u.runner().Run(ctx, u.Path, "snapshot", "restore", args.File,
		"--data-dir", args.DataDir,
		"--name", args.Name,
		"--initial-cluster", args.InitialCluster,
		"--initial-advertise-peer-urls", args.PeerURLs)
	if err != nil {
		return fmt.Errorf("etcdutl snapshot restore failed: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// parseStatusJSON 从 etcdutl 的合并输出里取出 status 的 JSON 对象。
// execx.Runner 返回合并输出，etcdutl 的 zap 日志也走 stderr 且同样是 JSON，
// 因此不能假设第一个 "{" 开头的行就是结果；只认同时含 hash/revision 两个字段的对象。
func parseStatusJSON(out []byte) (SnapshotStatus, error) {
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var keys map[string]jsonx.Value
		if err := jsonx.Unmarshal([]byte(line), &keys); err != nil {
			continue
		}
		if _, ok := keys["hash"]; !ok {
			continue
		}
		if _, ok := keys["revision"]; !ok {
			continue
		}
		var st SnapshotStatus
		if err := jsonx.Unmarshal([]byte(line), &st); err == nil {
			return st, nil
		}
	}
	return SnapshotStatus{}, fmt.Errorf("unexpected etcdutl snapshot status output (output: %s)", strings.TrimSpace(string(out)))
}

// isUnknownCommand 报告 etcdutl 的失败是否只是“没有这个子命令”。
// cobra 的文案是稳定的 "unknown command \"verify\" for \"etcdutl snapshot\""。
func isUnknownCommand(out []byte, err error) bool {
	text := strings.ToLower(string(out) + " " + errText(err))
	return strings.Contains(text, "unknown command") || strings.Contains(text, "unknown shorthand flag")
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
