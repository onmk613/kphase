package etcd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/output"
)

// 默认超时：etcd 单次请求（含每个 endpoint 的 dial）不应该无限阻塞，
// 否则调用方的 etcd 巡检会卡住。
const (
	// DefaultDialTimeout 是建立连接的默认超时。
	DefaultDialTimeout = 5 * time.Second
	// DefaultRequestTimeout 是单次 RPC 的默认超时。
	DefaultRequestTimeout = 10 * time.Second
)

// Config 是构造 Client 的参数。
// 在线部分（Endpoints + TLS + 可选用户名口令）来自 Provider 判定的形态。
type Config struct {
	// Endpoints 是 etcd 的 client URL 列表。
	Endpoints []string
	// TLS 是访问 etcd 的 CA 与客户端证书。
	TLS TLSFiles
	// DialTimeout / RequestTimeout 覆盖默认超时。
	DialTimeout    time.Duration
	RequestTimeout time.Duration
	// Report 接收进度与警告（例如“成员数为偶数”）。
	Report output.Reporter
	// Now 返回当前时间（健康探测的延迟计时）。
	Now func() time.Time
}

// API 是 kphase 需要的 etcd 能力集合。
// phase 依赖接口而不是 *Client，因此调用方可以注入实现；
// *Client 是唯一的真实实现（薄封装 clientv3）。
type API interface {
	// Health 探测每个 endpoint 并返回健康结论。
	Health(ctx context.Context) ([]MemberHealth, error)
	// Members 列出成员（含 learner 标记）。
	Members(ctx context.Context) ([]Member, error)
	// AddLearner 以 learner 身份加入成员；已存在时返回其 ID（幂等）。
	AddLearner(ctx context.Context, name string, peerURLs []string) (uint64, error)
	// Promote 把 learner 提升为投票成员；已是投票成员时返回 nil（幂等）。
	Promote(ctx context.Context, id uint64) error
	// RemoveMember 移除成员；已移除时返回 nil（幂等）。
	RemoveMember(ctx context.Context, id uint64) error
	// Status 返回一个 endpoint 的状态。
	Status(ctx context.Context, endpoint string) (Status, error)
	// CanRemoveMember 校验移除指定成员是否安全（learner 或已移除时总是安全）。
	CanRemoveMember(ctx context.Context, id uint64) error
	// Close 释放连接。
	Close() error
}

// rpc 是 Client 用到的 clientv3 子集。
// 把 RPC 面收窄成一个接口，实现可以替换成员解析、幂等与法定人数校验，
// 不需要真实 etcd；生产实现永远是 *clientv3.Client。
type rpc interface {
	// MemberList 带 OpOption：etcd 3.7 的 clientv3 在这里新增了可变参数
	// （过滤/超时选项），kphase 只调用不带选项的形式。
	MemberList(ctx context.Context, opts ...clientv3.OpOption) (*clientv3.MemberListResponse, error)
	MemberAddAsLearner(ctx context.Context, peerAddrs []string) (*clientv3.MemberAddResponse, error)
	MemberPromote(ctx context.Context, id uint64) (*clientv3.MemberPromoteResponse, error)
	MemberRemove(ctx context.Context, id uint64) (*clientv3.MemberRemoveResponse, error)
	Status(ctx context.Context, endpoint string) (*clientv3.StatusResponse, error)
	Get(ctx context.Context, key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error)
	Close() error
}

// Client 是 clientv3 的薄封装。
type Client struct {
	cfg Config
	cli rpc
}

// New 构造 etcd 客户端。
func New(cfg Config) (*Client, error) {
	cfg.applyDefaults()
	if len(cfg.Endpoints) == 0 {
		return nil, errors.New("etcd: endpoint list is empty: stacked requires a master in spec.hosts, external requires controlPlane.etcd.external.endpoints")
	}
	tlsCfg, err := TLSConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   cfg.Endpoints,
		DialTimeout: cfg.DialTimeout,
		TLS:         tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build etcd client (endpoints %v): %w; verify etcd is running, the certificates are readable, and port 2379 is reachable", cfg.Endpoints, err)
	}
	return &Client{cfg: cfg, cli: cli}, nil
}

// applyDefaults 填齐可选字段。
func (c *Config) applyDefaults() {
	if c.DialTimeout <= 0 {
		c.DialTimeout = DefaultDialTimeout
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.Report == nil {
		c.Report = output.Discard()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// Close 实现 API。
func (c *Client) Close() error {
	if c.cli == nil {
		return nil
	}
	return c.cli.Close()
}

// requestCtx 为单次 RPC 设置超时上界。
func (c *Client) requestCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok || c.cfg.RequestTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.cfg.RequestTimeout)
}

// Members 实现 API。
func (c *Client) Members(ctx context.Context) ([]Member, error) {
	ctx, cancel := c.requestCtx(ctx)
	defer cancel()
	resp, err := c.cli.MemberList(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read etcd member list (endpoints %v): %w; run `etcdctl endpoint health` first to check whether the cluster is available",
			c.cfg.Endpoints, err)
	}
	out := make([]Member, 0, len(resp.Members))
	for _, m := range resp.Members {
		out = append(out, Member{
			ID:         m.ID,
			Name:       m.Name,
			PeerURLs:   append([]string(nil), m.PeerURLs...),
			ClientURLs: append([]string(nil), m.ClientURLs...),
			IsLearner:  m.IsLearner,
		})
	}
	sortMembers(out)
	return out, nil
}

// Status 实现 API。
func (c *Client) Status(ctx context.Context, endpoint string) (Status, error) {
	ctx, cancel := c.requestCtx(ctx)
	defer cancel()
	resp, err := c.cli.Status(ctx, endpoint)
	if err != nil {
		return Status{Endpoint: endpoint}, fmt.Errorf("failed to read status of %s: %w", endpoint, err)
	}
	return statusFromResponse(endpoint, resp), nil
}

// statusFromResponse 转换 clientv3 的状态响应。
func statusFromResponse(endpoint string, resp *clientv3.StatusResponse) Status {
	return Status{
		Endpoint:         endpoint,
		MemberID:         resp.Header.GetMemberId(),
		Version:          resp.Version,
		DBSize:           resp.DbSize,
		Leader:           resp.Leader,
		RaftIndex:        resp.RaftIndex,
		RaftTerm:         resp.RaftTerm,
		RaftAppliedIndex: resp.RaftAppliedIndex,
		IsLearner:        resp.IsLearner,
		Errors:           append([]string(nil), resp.Errors...),
		Healthy:          len(resp.Errors) == 0,
	}
}

// Health 实现 API。
// 每个 endpoint 做两件事：
// 1. Status RPC：确认成员存活、拿到成员 ID、raft index 与自报错误；
// 2. 一次线性一致读（默认 Get）：只有能参与法定人数的成员才会成功，
// 这是“endpoint health”与“进程还在”的区别（与 etcdctl 一致）。
// 客户端证书没有读权限时 etcd 返回 permission denied：那依然证明成员在服务，
// 因此按健康处理。这里不 import rpctypes，用错误文本判断，代价是极端情况下
// 可能误判——健康结论只用于观察与准入校验，误判方向是“更严格”，可以接受。
func (c *Client) Health(ctx context.Context) ([]MemberHealth, error) {
	members, err := c.Members(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[uint64]Member{}
	for _, m := range members {
		byID[m.ID] = m
	}
	return c.probeEndpoints(ctx, byID), nil
}

// probeEndpoints 探测配置里的每个 endpoint（Health 与法定人数校验共用）。
func (c *Client) probeEndpoints(ctx context.Context, byID map[uint64]Member) []MemberHealth {
	out := make([]MemberHealth, 0, len(c.cfg.Endpoints))
	for _, endpoint := range c.cfg.Endpoints {
		out = append(out, c.probeEndpoint(ctx, endpoint, byID))
	}
	return out
}

// probeEndpoint 探测一个 endpoint 并聚合出健康结论（Health 的循环体）。
func (c *Client) probeEndpoint(ctx context.Context, endpoint string, byID map[uint64]Member) MemberHealth {
	start := c.cfg.Now()
	entry := MemberHealth{Endpoint: endpoint, Role: RoleVoting}
	st, err := c.Status(ctx, endpoint)
	entry.LatencyMS = c.cfg.Now().Sub(start).Milliseconds()
	if err != nil {
		entry.Healthy = false
		entry.Error = err.Error()
		return entry
	}
	entry.MemberID = st.MemberID
	entry.Status = &st
	if m, ok := byID[st.MemberID]; ok {
		entry.Member = m.Name
		entry.Role = m.Role()
	}
	entry.Healthy = st.Healthy
	if !st.Healthy {
		entry.Error = strings.Join(st.Errors, "; ")
		return entry
	}
	readCtx, readCancel := c.requestCtx(ctx)
	_, readErr := c.cli.Get(readCtx, "health")
	readCancel()
	if readErr != nil && !isPermissionDenied(readErr) {
		entry.Healthy = false
		entry.Error = fmt.Sprintf("linearizable read failed: %v", readErr)
	}
	return entry
}

// isPermissionDenied 报告鉴权拒绝（见 Health 的说明）。
func isPermissionDenied(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "permission denied")
}

// retryIdempotent 处理成员变更 RPC 的“响应丢失”情形：请求报错后立即重查
// 成员列表，幂等成立（变更其实已经生效）就按成功处理并发警告，否则返回
// fallback。AddLearner/Promote/RemoveMember 三处共用这套逻辑，
// 判定条件与文案通过回调表达。
func (c *Client) retryIdempotent(ctx context.Context, settled func(members []Member) bool, warn func(), fallback error) error {
	if again, lerr := c.Members(context.WithoutCancel(ctx)); lerr == nil && settled(again) {
		warn()
		return nil
	}
	return fallback
}

// AddLearner 实现 API。
func (c *Client) AddLearner(ctx context.Context, name string, peerURLs []string) (uint64, error) {
	if name == "" {
		return 0, errors.New("etcd: member name is empty: use --node to specify this host's name in the cluster configuration")
	}
	if len(peerURLs) == 0 {
		return 0, fmt.Errorf("etcd: member %s has no peer URL: check the local address and port %d", name, constants.EtcdPeerPort)
	}
	cur, err := c.Members(ctx)
	if err != nil {
		return 0, err
	}
	if m, ok, err := FindMember(cur, name, peerURLs); err != nil {
		return 0, err
	} else if ok {
		c.cfg.Report.Infof("etcd member %s (id %x) already exists; skipping learner add", memberLabel(m), m.ID)
		return m.ID, nil
	}
	c.warnEvenMembers(cur)
	ctx, cancel := c.requestCtx(ctx)
	defer cancel()
	resp, err := c.cli.MemberAddAsLearner(ctx, peerURLs)
	if err != nil {
		// 响应可能在网络层丢失：重新查一次，成员已存在就是成功。
		var added Member
		rerr := c.retryIdempotent(ctx,
			func(again []Member) bool {
				m, ok, ferr := FindMember(again, name, peerURLs)
				if ferr != nil {
					return false
				}
				added = m
				return ok
			},
			func() {
				c.cfg.Report.Warnf("learner add request returned an error but the member already exists (id %x): treating as success (%v)", added.ID, err)
			},
			fmt.Errorf("failed to add learner %s (%v): %w; %s",
				name, peerURLs, err, learnerAddHint(cur, err)))
		if rerr == nil {
			return added.ID, nil
		}
		return 0, rerr
	}
	id := resp.Member.ID
	c.cfg.Report.Infof("added %s (id %x) to the cluster as a learner; promote it after it catches up (the etcd phase does this automatically)", name, id)
	return id, nil
}

// learnerAddHint 为 MemberAddAsLearner 的失败补充针对性提示。
// etcd 同一时刻只允许一个 learner："too many learners" 不是网络或配置问题，
// 而是上一个 learner 还没 promote；此时列出它，让操作者决定等待还是移除。
func learnerAddHint(members []Member, err error) string {
	if !strings.Contains(strings.ToLower(err.Error()), "too many learner") {
		return "confirm the cluster is healthy (`etcdctl endpoint health`) and that the address in spec.hosts is this host's address"
	}
	for _, m := range members {
		if m.IsLearner {
			return fmt.Sprintf(
				"etcd allows only one learner at a time, and the cluster already has an unpromoted learner %s (id %x): wait for it to catch up and be promoted, then retry, or remove it with `etcdctl member remove %x` and retry",
				memberLabel(m), m.ID, m.ID)
		}
	}
	return "etcd allows only one learner at a time: the cluster already has an unpromoted learner (check IsLearner with `etcdctl member list`); retry after it is promoted or removed with `etcdctl member remove`"
}

// warnEvenMembers 在成员数为偶数时给出警告。
// 要求“每次只增减一个成员”：偶数成员的容错是 n/2-1，
// 加入一个成员会让它在“先降后升”的区间里抖动，因此只警告、不拒绝
// （拒绝会把运维逼到手工改集群状态，更危险）。
func (c *Client) warnEvenMembers(members []Member) {
	voters := 0
	for _, m := range members {
		if !m.IsLearner {
			voters++
		}
	}
	if voters == 0 {
		return
	}
	if voters%2 == 0 {
		c.cfg.Report.Warnf("the current voter count is even (%d) and the fault tolerance is %d; adding one member makes it odd (%d) and improves fault tolerance; confirm this is a single-member change",
			voters, voters/2-1, voters+1)
		return
	}
	c.cfg.Report.Warnf("after adding, the voter count will be even (%d) and fault tolerance stays %d (an even member count does not improve fault tolerance); add one member at a time to reach an odd count (%d) if you want more fault tolerance",
		voters+1, voters/2, voters+2)
}

// Promote 实现 API。
func (c *Client) Promote(ctx context.Context, id uint64) error {
	members, err := c.Members(ctx)
	if err != nil {
		return err
	}
	if m, ok := MemberByID(members, id); ok && !m.IsLearner {
		c.cfg.Report.Infof("etcd member %s (id %x) is already a voting member; no promote needed", memberLabel(m), id)
		return nil
	}
	ctx, cancel := c.requestCtx(ctx)
	defer cancel()
	if _, err := c.cli.MemberPromote(ctx, id); err != nil {
		return c.retryIdempotent(ctx,
			func(again []Member) bool {
				m, ok := MemberByID(again, id)
				return ok && !m.IsLearner
			},
			func() {
				c.cfg.Report.Warnf("promote request returned an error but the member is already a voting member (id %x): treating as success (%v)", id, err)
			},
			fmt.Errorf("failed to promote member %x: %w; etcd rejects promotion until the learner catches up, retry later (check RaftIndex with `etcdctl member list`)", id, err))
	}
	return nil
}

// RemoveMember 实现 API。
func (c *Client) RemoveMember(ctx context.Context, id uint64) error {
	members, err := c.Members(ctx)
	if err != nil {
		return err
	}
	m, ok := MemberByID(members, id)
	if !ok {
		c.cfg.Report.Infof("etcd member %x is no longer in the cluster; skipping remove", id)
		return nil
	}
	ctx, cancel := c.requestCtx(ctx)
	defer cancel()
	if _, err := c.cli.MemberRemove(ctx, id); err != nil {
		return c.retryIdempotent(ctx,
			func(again []Member) bool {
				_, still := MemberByID(again, id)
				return !still
			},
			func() {
				c.cfg.Report.Warnf("remove request returned an error but the member is no longer in the cluster (id %x): treating as success (%v)", id, err)
			},
			fmt.Errorf("failed to remove member %s (id %x): %w; first run `etcdctl endpoint health` on the cluster to confirm quorum", memberLabel(m), id, err))
	}
	c.cfg.Report.Infof("removed etcd member %s (id %x)", memberLabel(m), id)
	return nil
}

// CanRemoveMember 实现 API：移除指定成员前校验。
func (c *Client) CanRemoveMember(ctx context.Context, id uint64) error {
	members, err := c.Members(ctx)
	if err != nil {
		return err
	}
	m, ok := MemberByID(members, id)
	if !ok {
		// 已经不在集群里：移除是幂等的，安全。
		return nil
	}
	return c.checkRemoval(ctx, members, m)
}

// checkRemoval 实现法定人数与安全校验。
// 规则（target 是确定要移除的成员）：
//  1. 不能移除最后一个投票成员（剩余 0 个成员时数据不可访问）；
//  2. 剩余健康成员必须仍构成新集群的法定人数（majority）；
//     “剩余 ≥2 时至少 2 个健康”被它覆盖（Quorum(n≥2) ≥ 2），不再单列；
//  3. 剩余成员数为偶数、或只剩 1 个成员时给出警告（不拒绝）——
//
// “每次只增减一个成员”由调用方保证，这里只提示风险。
func (c *Client) checkRemoval(ctx context.Context, members []Member, target Member) error {
	if target.IsLearner {
		// learner 不参与投票，移除它不影响法定人数。
		return nil
	}
	health, err := c.healthByMember(ctx)
	if err != nil {
		return err
	}
	voters := 0
	healthyVoters := 0
	for _, m := range members {
		if m.IsLearner {
			continue
		}
		voters++
		if health[m.ID] {
			healthyVoters++
		}
	}
	remaining := voters - 1
	healthyRemaining := healthyVoters
	if health[target.ID] {
		healthyRemaining--
	}
	if healthyRemaining < 0 {
		healthyRemaining = 0
	}
	switch {
	case remaining < 1:
		return errors.New("cannot remove the last voting member: with zero members left the cluster data becomes inaccessible; to retire the whole cluster, run kphase reset on each host")
	case healthyRemaining < Quorum(remaining):
		return fmt.Errorf("only %d healthy voting members would remain, below the quorum for the new cluster (%d voting members require %d): fix the unhealthy members first (`etcdctl endpoint health`), then remove; or handle the failed node manually on a master with `etcdctl member remove` + `kubectl delete node`",
			healthyRemaining, remaining, Quorum(remaining))
	}
	if remaining == 1 {
		c.cfg.Report.Warnf("only one voting member would remain and the cluster would have no fault tolerance; recommended only for single-node deployments")
	}
	if remaining%2 == 0 {
		c.cfg.Report.Warnf("the voter count would be even (%d) after removal, reducing fault tolerance; keep an odd count (3 or 5) and remove one member at a time", remaining)
	}
	return nil
}

// healthByMember 返回成员 ID → 是否健康（依据配置里的 endpoints）。
// 健康判定复用 probeEndpoint：Status 只说明进程还能应答，必须再做一次线性
// 一致读，确认该成员仍能参与法定人数。checkRemoval 用这里的结论做移除闸门，
// 不能只看 Status，否则一个与 leader 失联的成员会被算作健康投票者。
// 只统计配置范围内的 endpoint：不在配置里的成员无法探测，按“不健康”处理，
// 这样校验会偏保守（宁可拒绝，也不要移除后失去法定人数）。
func (c *Client) healthByMember(ctx context.Context) (map[uint64]bool, error) {
	members, err := c.Members(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[uint64]Member{}
	for _, m := range members {
		byID[m.ID] = m
	}
	out := map[uint64]bool{}
	reachable := 0
	var lastErr error
	for _, h := range c.probeEndpoints(ctx, byID) {
		if h.Status == nil {
			if h.Error != "" {
				lastErr = errors.New(h.Error)
			}
			continue
		}
		reachable++
		out[h.MemberID] = h.Healthy
	}
	if reachable == 0 {
		if lastErr == nil {
			lastErr = errors.New("no endpoint returned a status response")
		}
		return nil, fmt.Errorf("cannot reach any etcd endpoint (%v): %w; cannot safely change membership while the cluster is unreachable", c.cfg.Endpoints, lastErr)
	}
	return out, nil
}

// 纯成员工具（quorum/FindMember/MemberByID/SamePeerURL/InitialCluster/
// PeerURLs/ClientURLs/sortMembers/memberLabel）在 members.go。
