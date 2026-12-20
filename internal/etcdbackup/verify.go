package etcdbackup

import (
	"context"
	"errors"
	"fmt"

	"github.com/onmk613/kphase/internal/util/output"
)

// VerifyOptions 是 verify 的全部依赖；create 在快照后也走同一条校验。
type VerifyOptions struct {
	// File 是快照路径。
	File string
	// Utl 执行 etcdutl；Path 为空时按 BinDir 解析。
	Utl EtcdUtl
	// BinDir 是物料安装目录（/usr/local/bin）。
	BinDir string
	// Store 读取快照与 meta；nil 用 OSStore。
	Store Store
	// Report 接收进度消息。
	Report output.Reporter
}

// VerifyResult 是 verify 的输出；create 也用它回填 hash/revision/totalKey。
//
// SnapshotStatus 内嵌：--output json 时 etcdutl 的字段原样透出（hash/revision/
// totalKey/totalSize/version），kphase 自己的字段并列在同一层。
type VerifyResult struct {
	// File 是快照路径。
	File string `json:"file"`
	// Size 是文件字节数（含 etcd 追加的 sha256 尾部）。
	Size int64 `json:"size"`
	// SHA256 是整个文件的 "sha256:<hex>"。
	SHA256 string `json:"sha256"`
	SnapshotStatus
	// IntegrityChecked 表示 etcdutl snapshot verify 已执行（该版本不支持时为 false）。
	IntegrityChecked bool `json:"integrityChecked"`
	// IntegrityOK 表示 snapshot verify 通过。
	IntegrityOK bool `json:"integrityOk"`
	// Meta 是旁边的 .meta.json（存在时）。
	Meta *Meta `json:"meta,omitzero"`
	// MetaMatch 表示 meta 存在且与文件一致。
	MetaMatch bool `json:"metaMatch"`
	// Warnings 是不影响结论的提示。
	Warnings []string `json:"warnings,omitempty"`
}

// ErrMetaMismatch 表示快照与 .meta.json 对不上。
var ErrMetaMismatch = errors.New("snapshot does not match its metadata")

// Verify 校验一份快照：etcdutl status（bolt 完整性 + crc32）、可选的 snapshot verify、
// 以及与 .meta.json 的一致性。任何一项不过都返回错误，restore 以它为准。
func Verify(ctx context.Context, opts *VerifyOptions) (*VerifyResult, error) {
	o, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	res := &VerifyResult{File: o.File}
	if !o.Store.Exists(o.File) {
		return res, fmt.Errorf("snapshot file %s does not exist or is not a regular file", o.File)
	}
	if res.Size, err = o.Store.Size(o.File); err != nil {
		return res, err
	}
	if res.SHA256, err = o.Store.SHA256(o.File); err != nil {
		return res, err
	}

	st, err := o.Utl.Status(ctx, o.File)
	if err != nil {
		return res, err
	}
	res.SnapshotStatus = st
	o.Report.Infof("snapshot %s: revision=%d keys=%d size=%s hash=%s", o.File, st.Revision, st.TotalKey, humanBytes(st.TotalSize), st.HashHex())

	// meta 存在才比对：etcdctl snapshot save 产生的快照没有 meta，仍然可以校验。
	meta, err := o.Store.ReadMeta(o.File)
	if err != nil {
		return res, err
	}
	if meta != nil {
		res.Meta = meta
		if diff := metaDiff(meta, res); diff != "" {
			return res, fmt.Errorf("%w: %s; the file was modified or overwritten after the snapshot, or %s belongs to another snapshot", ErrMetaMismatch, diff, MetaPath(o.File))
		}
		res.MetaMatch = true
	}

	supported, err := o.Utl.Verify(ctx, o.File)
	res.IntegrityChecked = supported
	if err != nil {
		return res, err
	}
	res.IntegrityOK = supported
	if !supported {
		res.Warnings = append(res.Warnings, "this etcdutl does not support snapshot verify; only snapshot status was checked")
		o.Report.Warnf("%s", res.Warnings[0])
	}
	return res, nil
}

// withDefaults 补齐可选依赖。
func (o *VerifyOptions) withDefaults() (*VerifyOptions, error) {
	if o == nil || o.File == "" {
		return nil, errors.New("snapshot path is empty")
	}
	if o.Store == nil {
		o.Store = NewOSStore()
	}
	if o.Utl.Path == "" {
		p, err := ResolveEtcdUtl(o.BinDir)
		if err != nil {
			return nil, err
		}
		o.Utl.Path = p
	}
	if o.Report == nil {
		o.Report = output.Discard()
	}
	return o, nil
}

// metaDiff 返回 meta 与实际文件不一致的描述；一致时返回空串。
// 只比对 meta 里记录了的字段：创建时缺 etcdutl 的快照没有 hash/revision，不能因此误报。
func metaDiff(meta *Meta, res *VerifyResult) string {
	var diffs []string
	if d := meta.Snapshot; d.SHA256 != "" && d.SHA256 != res.SHA256 {
		diffs = append(diffs, fmt.Sprintf("sha256 recorded as %s, actual %s", d.SHA256, res.SHA256))
	}
	if d := meta.Snapshot; d.Size != 0 && d.Size != res.Size {
		diffs = append(diffs, fmt.Sprintf("size recorded as %d, actual %d", d.Size, res.Size))
	}
	if d := meta.Snapshot; d.Hash != "" && d.Hash != res.HashHex() {
		diffs = append(diffs, fmt.Sprintf("etcd hash recorded as %s, actual %s", d.Hash, res.HashHex()))
	}
	if d := meta.Snapshot; d.Revision != 0 && d.Revision != res.Revision {
		diffs = append(diffs, fmt.Sprintf("revision recorded as %d, actual %d", d.Revision, res.Revision))
	}
	switch len(diffs) {
	case 0:
		return ""
	case 1:
		return diffs[0]
	default:
		return fmt.Sprintf("%s (and %d more)", diffs[0], len(diffs)-1)
	}
}

// humanBytes 把字节数渲染为人可读形式（MiB/GiB）。
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	for _, u := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, u)
		}
	}
	return fmt.Sprintf("%.1f PiB", value/unit)
}
