package etcdbackup

import (
	"fmt"
	"time"

	"github.com/onmk613/kphase/internal/jsonx"
)

// MetaSuffix 是元数据文件后缀：每份快照旁边都有 <file>.meta.json。
const MetaSuffix = ".meta.json"

// MetaPath 返回快照对应的元数据文件路径。
func MetaPath(file string) string { return file + MetaSuffix }

// Meta 是随快照写出的 .meta.json：记录快照“从哪来”。
// 它是恢复时的第一道闸门——clusterID 不一致就拒绝。把 A 集群的快照恢复到 B
// 不会报错，但 PKI 不同，apiserver 起来后所有对象都对不上证书，用户却以为恢复
// 成功了；这类错误必须在动手之前被挡住，而不是事后排障。
type Meta struct {
	// ClusterID 是集群身份（与本机 node.yaml 的 clusterID 比对）。
	ClusterID string `json:"clusterID"`
	// Release 是创建快照时节点的 kphase release。
	Release string `json:"release"`
	// NodeName 是创建快照的成员名（etcd --name）。
	NodeName string `json:"nodeName"`
	// MemberID 是创建快照的 etcd 成员 ID（十六进制）。
	MemberID string `json:"memberID"`
	// TakenAt 是快照开始时间（UTC）。
	TakenAt time.Time `json:"takenAt"`
	// EtcdVersion 是产生快照的 etcd 版本。
	EtcdVersion string `json:"etcdVersion,omitempty"`
	// KubernetesVersion 是集群生效的 Kubernetes 版本。
	KubernetesVersion string `json:"kubernetesVersion"`
	// Snapshot 是快照文件摘要；Hash/Revision/TotalKey 为空表示创建时未能校验。
	Snapshot SnapshotDigest `json:"snapshot"`
}

// SnapshotDigest 是快照文件的摘要。
// SHA256/Size 用于 verify 时确认“文件没被改动或覆盖”，Hash/Revision/TotalKey
// 直接来自 etcdutl snapshot status，便于不装 etcdutl 的机器也能看出快照新旧。
type SnapshotDigest struct {
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	Hash     string `json:"hash,omitempty"`
	Revision int64  `json:"revision,omitzero"`
	TotalKey int    `json:"totalKey,omitzero"`
}

// MarshalMeta 序列化元数据（带缩进与结尾换行，方便直接 cat）。
func MarshalMeta(m *Meta) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("snapshot metadata is empty")
	}
	data, err := jsonx.MarshalIndent(m)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize snapshot metadata: %w", err)
	}
	return append(data, '\n'), nil
}

// ParseMeta 解析元数据。未知字段被忽略而不是拒绝：meta 只承载来源信息，
// 未来版本新增字段不应让旧二进制拒绝一份完好的快照；真正守门的是 clusterID。
func ParseMeta(data []byte) (*Meta, error) {
	m := &Meta{}
	if err := jsonx.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("failed to parse snapshot metadata: %w", err)
	}
	return m, nil
}
