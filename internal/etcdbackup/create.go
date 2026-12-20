package etcdbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/util/output"
)

// DefaultSnapshotTimeout 是等待一条快照流的最长时间。
// 数据目录配额默认 2GiB（etcd.quota-backend-bytes），网络盘上写几分钟很正常，
// 不能用普通 RPC 的 10s。
const DefaultSnapshotTimeout = 15 * time.Minute

// CreateOptions 是 create 的全部依赖。
type CreateOptions struct {
	// File 是快照输出路径（位置参数）。
	File string
	// Local 是已解析的本机身份（必须是堆叠 etcd 的 master）。
	Local *Local
	// Cluster 是集群配置（取 kubernetes 版本写进 meta）。
	Cluster *clusterconfig.Cluster
	// NewClient 构造快照客户端；nil 用 NewClientV3。
	NewClient ClientFactory
	// CheckPKI 检查客户端三件套存在；nil 用 CheckPKI。
	CheckPKI func(files etcd.TLSFiles) error
	// Store 落盘快照与 meta；nil 用 OSStore。
	Store Store
	// Utl 快照后的校验；Path 为空时按 BinDir 解析。
	Utl EtcdUtl
	// BinDir 是物料安装目录（/usr/local/bin）。
	BinDir string
	// SnapshotTimeout 限制单次快照流；<=0 用 DefaultSnapshotTimeout。
	SnapshotTimeout time.Duration
	// DryRun 只打印计划，不连接 etcd、不写文件。
	DryRun bool
	// Report 接收进度。
	Report output.Reporter
	// Now 返回当前时间（takenAt 与耗时）；nil 用 time.Now。
	Now func() time.Time
}

// CreateResult 是 create 的输出；table 与 json/yaml 共用。
type CreateResult struct {
	// File 是快照路径；MetaFile 是旁边的 .meta.json。
	File     string `json:"file"`
	MetaFile string `json:"metaFile"`
	// NodeName / ClusterID / MemberID 描述快照来源。
	NodeName  string `json:"nodeName"`
	ClusterID string `json:"clusterID,omitempty"`
	MemberID  string `json:"memberID"`
	// TakenAt 是快照开始时间（UTC）。
	TakenAt time.Time `json:"takenAt"`
	// DurationMS 是拉取快照的耗时。
	DurationMS int64 `json:"durationMs"`
	// Release / EtcdVersion / KubernetesVersion 是版本信息。
	Release           string `json:"release,omitempty"`
	EtcdVersion       string `json:"etcdVersion"`
	KubernetesVersion string `json:"kubernetesVersion"`
	// Size / SHA256 是文件摘要。
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Revision / TotalKey / Hash 来自 etcdutl snapshot status。
	Revision int64  `json:"revision"`
	TotalKey int    `json:"totalKey"`
	Hash     string `json:"hash"`
	// Verified 表示快照后立即做的校验通过。
	Verified bool `json:"verified"`
	// DryRun 表示只打印了计划。
	DryRun bool `json:"dryRun"`
	// Plan 是 dry-run 将执行的步骤（--output json 时可机器读取）。
	Plan []string `json:"plan,omitempty"`
	// Warnings 是不影响结论的提示。
	Warnings []string `json:"warnings,omitempty"`
}

// Create 在堆叠 etcd 的本机成员上创建快照：
//
//  1. 前置：三件套存在、etcdutl 可用、目标文件不存在（不覆盖已有快照）；
//  2. 连接 127.0.0.1:2379 取成员状态，流式写快照（边写边算 sha256，临时文件 + fsync + rename）；
//  3. 立即用 etcdutl 校验，把 hash/revision/totalKey 回填到结果；
//  4. 写出 .meta.json（clusterID 等，restore 用它拒绝“别的集群的快照”）。
//
// 任何一步失败都保留已写的快照文件供排查，但不会写 meta：没有 meta 的快照
// 不会被 restore 默认接受。
func Create(ctx context.Context, opts *CreateOptions) (*CreateResult, error) {
	o, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	res := &CreateResult{
		File:              o.File,
		MetaFile:          MetaPath(o.File),
		NodeName:          o.Local.NodeName,
		ClusterID:         o.Local.ClusterID,
		Release:           o.Local.Release,
		KubernetesVersion: KubernetesVersion(o.Cluster),
		DryRun:            o.DryRun,
	}
	cfg, err := o.Local.ClientConfig()
	if err != nil {
		return res, err
	}
	if err := o.CheckPKI(cfg.TLS); err != nil {
		return res, err
	}
	if o.DryRun {
		res.Plan = []string{
			"check etcd client certificates " + strings.Join([]string{cfg.TLS.CAFile, cfg.TLS.CertFile, cfg.TLS.KeyFile}, " / "),
			"pull a snapshot from " + cfg.Endpoints[0] + " to " + o.File + " (temp file + fsync + rename, 0600)",
			"validate the snapshot with " + o.Utl.Path + " snapshot status",
			"write " + res.MetaFile,
		}
		o.Report.Infof("dry-run: the following steps would run (no etcd connection, no files written)")
		for _, s := range res.Plan {
			o.Report.Infof("  - %s", s)
		}
		return res, nil
	}
	if o.Store.Exists(o.File) {
		return res, fmt.Errorf("snapshot file %s already exists: choose another file name, or move the old snapshot first (kphase does not overwrite existing snapshots)", o.File)
	}

	start := o.Now()
	meta := &Meta{
		ClusterID:         o.Local.ClusterID,
		Release:           o.Local.Release,
		NodeName:          o.Local.NodeName,
		TakenAt:           start.UTC(),
		KubernetesVersion: res.KubernetesVersion,
	}

	// 1. 连接并记录成员状态。
	step := o.Report.Step("connect to the local etcd")
	cli, err := o.NewClient(cfg)
	if err != nil {
		step(err)
		return res, err
	}
	defer func() { _ = cli.Close() }()
	st, err := cli.Status(ctx)
	if err != nil {
		step(err)
		return res, err
	}
	meta.MemberID = fmt.Sprintf("%x", st.MemberID)
	meta.EtcdVersion = st.Version
	o.Report.Debugf("local member %s (id %s), etcd %s, raftIndex=%d", o.Local.NodeName, meta.MemberID, st.Version, st.RaftIndex)
	if err := cli.Healthy(ctx); err != nil {
		step(err)
		return res, fmt.Errorf("refusing to create a snapshot: cannot confirm the local etcd member can still participate in quorum (a minority member snapshot may contain stale data): %w", err)
	}
	step(nil)

	// 2. 流式写快照：边写边算 sha256，避免对数 GiB 文件再读一遍。
	step = o.Report.Step("write snapshot")
	h := sha256.New()
	var written int64
	sctx, cancel := context.WithTimeout(ctx, o.SnapshotTimeout)
	defer cancel()
	err = o.Store.WriteSnapshot(o.File, func(w io.Writer) error {
		sr, err := cli.Snapshot(sctx)
		if err != nil {
			return err
		}
		defer func() { _ = sr.Body.Close() }()
		if sr.Version != "" {
			meta.EtcdVersion = sr.Version
		}
		n, err := io.Copy(io.MultiWriter(w, h), sr.Body)
		written = n
		return err
	})
	if err != nil {
		step(err)
		return res, fmt.Errorf("snapshot did not complete: %w; the temporary file has been cleaned up, fix the cause and retry", err)
	}
	res.Size = written
	res.SHA256 = "sha256:" + hex.EncodeToString(h.Sum(nil))
	meta.Snapshot = SnapshotDigest{Size: written, SHA256: res.SHA256}
	res.DurationMS = o.Now().Sub(start).Milliseconds()
	o.Report.Debugf("wrote %s (%s, took %s)", o.File, humanBytes(written), time.Duration(res.DurationMS)*time.Millisecond)
	step(nil)

	// 3. 立即校验：hash/revision/totalKey 只有 etcdutl 能给；校验不过的快照
	//    不写 meta，restore 默认不会接受它。
	step = o.Report.Step("validate snapshot")
	vr, err := Verify(ctx, &VerifyOptions{File: o.File, Utl: o.Utl, Store: o.Store, Report: o.Report})
	if err != nil {
		step(err)
		return res, fmt.Errorf("snapshot %s was written but validation failed: %w; the file was kept for investigation, delete it after fixing the issue and rerun create", o.File, err)
	}
	res.SnapshotStatusFields(vr)
	meta.Snapshot.Hash = vr.HashHex()
	meta.Snapshot.Revision = vr.Revision
	meta.Snapshot.TotalKey = vr.TotalKey
	res.Verified = true
	res.Warnings = append(res.Warnings, vr.Warnings...)
	step(nil)

	// 4. 写 meta。
	step = o.Report.Step("write metadata")
	if err := o.Store.WriteMeta(o.File, meta); err != nil {
		step(err)
		return res, err
	}
	res.TakenAt = meta.TakenAt
	res.MemberID = meta.MemberID
	res.EtcdVersion = meta.EtcdVersion
	step(nil)
	return res, nil
}

// SnapshotStatusFields 把校验结果里的 etcdutl 字段回填到结果。
func (r *CreateResult) SnapshotStatusFields(vr *VerifyResult) {
	if r == nil || vr == nil {
		return
	}
	r.Revision = vr.Revision
	r.TotalKey = vr.TotalKey
	r.Hash = vr.HashHex()
}

// withDefaults 补齐可选依赖并做前置检查。
func (o *CreateOptions) withDefaults() (*CreateOptions, error) {
	if o == nil || o.File == "" {
		return nil, errors.New("snapshot path is empty")
	}
	abs, err := filepath.Abs(o.File)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve snapshot path %s: %w", o.File, err)
	}
	o.File = abs
	if o.Local == nil {
		return nil, errors.New("local identity (Local) is required: resolve cluster.yaml and node.yaml first")
	}
	if o.NewClient == nil {
		o.NewClient = NewClientV3
	}
	if o.CheckPKI == nil {
		o.CheckPKI = CheckPKI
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
	if o.SnapshotTimeout <= 0 {
		o.SnapshotTimeout = DefaultSnapshotTimeout
	}
	if o.Report == nil {
		o.Report = output.Discard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// 快照落在 etcd 数据目录里会在 restore 改名数据目录时一起被挪走，恢复必然失败；
	// 落在 kphase 数据目录下则会被 reset --purge 删除，至少要提醒。
	if underDir(abs, o.Local.DataDir) {
		return nil, fmt.Errorf("snapshot %s cannot be stored inside the etcd data directory %s: restore renames the entire data directory and the snapshot would disappear with it; store it on external storage", abs, o.Local.DataDir)
	}
	if underDir(abs, constants.KphaseDir) {
		o.Report.Warnf("snapshot %s is under %s: kphase reset --purge deletes that directory; store the snapshot on external storage", abs, constants.KphaseDir)
	}
	return o, nil
}

// underDir 报告 path 是否位于 dir 之内（不含 dir 本身）。
func underDir(path, dir string) bool {
	if dir == "" {
		return false
	}
	return strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
