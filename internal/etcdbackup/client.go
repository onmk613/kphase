package etcdbackup

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/onmk613/kphase/internal/etcd"
)

// SnapshotClient 是 create 需要的 etcd 能力子集（clientv3 Maintenance 的窄接口）。
// internal/etcd.API 只覆盖安装期的成员/状态 RPC，没有快照流，因此这里单独声明；
// 可替换为不连真实 etcd 的实现。
type SnapshotClient interface {
	// Status 返回本机 endpoint 的成员与 raft 状态。
	Status(ctx context.Context) (MemberStatus, error)
	// Healthy 做一次线性一致读，只有仍能参与 quorum 的成员才成功。
	// 少数派/失联成员即使进程活着，也拿不到最新快照。
	Healthy(ctx context.Context) error
	// Snapshot 打开一条快照流；调用方负责关闭 Body。
	Snapshot(ctx context.Context) (*SnapshotStream, error)
	// Close 释放连接。
	Close() error
}

// MemberStatus 是本机 etcd 成员在快照前的状态。
type MemberStatus struct {
	// MemberID 是本机成员 ID（十六进制写入 meta）。
	MemberID uint64
	// Version 是本机 etcd 版本。
	Version string
	// RaftIndex 是快照前的 raft committed index。
	RaftIndex uint64
}

// SnapshotStream 是一条正在读取的快照流。
type SnapshotStream struct {
	// Version 是产生快照的 etcd 版本（SnapshotWithVersion 返回）。
	Version string
	// Body 是快照字节流（bolt db + sha256 尾部）。
	Body io.ReadCloser
}

// ClientFactory 由 etcd.Config 构造 SnapshotClient；生产用 NewClientV3。
type ClientFactory func(cfg etcd.Config) (SnapshotClient, error)

// clientV3 是 SnapshotClient 的生产实现：薄封装 clientv3.Client。
type clientV3 struct {
	cli      *clientv3.Client
	endpoint string
}

// NewClientV3 用 clientv3 构造 SnapshotClient。
//
// 不经过 internal/etcd.Client：它刻意只暴露安装期的成员/状态 RPC（见其 API），
// 快照需要 Maintenance.SnapshotWithVersion，所以这里直接持有 clientv3.Client；
// 端点与 TLS 三件套的语义仍来自 internal/etcd（Provider.ClientConfig）。
func NewClientV3(cfg etcd.Config) (SnapshotClient, error) {
	if len(cfg.Endpoints) == 0 {
		return nil, errors.New("etcd: endpoint list is empty: stacked etcd requires the master role")
	}
	dial := cfg.DialTimeout
	if dial <= 0 {
		dial = etcd.DefaultDialTimeout
	}
	tlsCfg, err := clientTLS(cfg.TLS)
	if err != nil {
		return nil, err
	}
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   cfg.Endpoints,
		DialTimeout: dial,
		TLS:         tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build etcd client (endpoints %v): %w; verify etcd is running, the certificates are readable, and port 2379 is reachable", cfg.Endpoints, err)
	}
	return &clientV3{cli: cli, endpoint: cfg.Endpoints[0]}, nil
}

// clientTLS 复用 internal/etcd 的 TLS 拼装：同一套三件套、同一套错误文案，
// 快照客户端与成员管理客户端看到的 TLS 语义必须一致。
func clientTLS(files etcd.TLSFiles) (*tls.Config, error) {
	return etcd.TLSConfig(files)
}

// Status 实现 SnapshotClient。
func (c *clientV3) Status(ctx context.Context) (MemberStatus, error) {
	resp, err := c.cli.Status(ctx, c.endpoint)
	if err != nil {
		return MemberStatus{}, fmt.Errorf("failed to read local etcd status (%s): %w; verify etcd.service is running and the certificates under /etc/kubernetes/pki/etcd are readable", c.endpoint, err)
	}
	st := MemberStatus{Version: resp.Version, RaftIndex: resp.RaftIndex}
	if resp.Header != nil {
		st.MemberID = resp.Header.GetMemberId()
	}
	return st, nil
}

// Healthy 实现 SnapshotClient：用一次线性一致读确认本机仍属于 quorum。
// 仅 Status RPC 成功不代表成员能读到最新已提交数据；没有 quorum 的成员
// 仍可服务 Maintenance.Snapshot，快照会悄悄落后。
func (c *clientV3) Healthy(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := c.cli.Get(readCtx, "health"); err != nil {
		// etcd auth 下客户端证书没有读权限时，至少证明成员在服务；与
		// internal/etcd.Health 的判定保持一致。
		if strings.Contains(strings.ToLower(err.Error()), "permission denied") {
			return nil
		}
		return fmt.Errorf("etcd linearizable read failed (this member may have lost quorum or is far behind): %w", err)
	}
	return nil
}

// Snapshot 实现 SnapshotClient。
func (c *clientV3) Snapshot(ctx context.Context) (*SnapshotStream, error) {
	sr, err := c.cli.Maintenance.SnapshotWithVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to open snapshot stream (%s): %w; verify etcd.service is healthy (journalctl -u etcd)", c.endpoint, err)
	}
	if sr == nil || sr.Snapshot == nil {
		return nil, fmt.Errorf("etcd returned an empty snapshot stream (%s)", c.endpoint)
	}
	return &SnapshotStream{Version: sr.Version, Body: sr.Snapshot}, nil
}

// Close 实现 SnapshotClient。
func (c *clientV3) Close() error { return c.cli.Close() }
