package etcd

import (
	"context"
	"errors"
	"fmt"
	"time"

	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/phase"
)

// runJoin 把本机作为 learner 加入已有集群，追平后 promote。
//
// 如果 AddLearner 之后任一步失败，会回滚本次 join：停本机 etcd、删除刚写入的
// 数据目录、再把 learner 从集群移除（见 cleanupFailedJoin）。只移除成员是不够的：
// 下一次 join 会以新的成员 ID 配着旧数据目录启动，etcd 永远加入不了。
// 因此 join 失败后不是“原地续跑”，而是修复原因后从头重新加入。
func (p *Phase) runJoin(ctx context.Context, c *phase.Context, prov etcdapi.Provider) (err error) {
	local := prov.Local()
	if !local.Member {
		return fmt.Errorf("host %q is not an etcd member in the configuration (%s): local etcd requires the master role", local.Name, prov.Form())
	}
	if !configuredMember(prov, local.Name) &&
		(local.Name != c.NodeName() || !configuredMember(prov, c.ConfigName())) {
		return fmt.Errorf("host %q is not among the etcd members declared in the cluster configuration (%v): add the node to cluster.hosts in cluster.yaml, deploy the new configuration, then run etcd join",
			local.Name, prov.ConfiguredNames())
	}
	cli, err := p.client(c, prov)
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }()
	members, err := cli.Members(ctx)
	if err != nil {
		return fmt.Errorf("%w; joining requires reading cluster state from an existing member (first run `etcdctl endpoint health` with the cluster certificates on any master)", err)
	}
	member, isMember, err := etcdapi.FindMember(members, local.Name, local.PeerURLs)
	if err != nil {
		return err
	}
	if isMember && !member.IsLearner && !p.dataInitialized(prov) {
		// 投票成员还在集群里，但本机数据目录没了（重装/手工删除）：空数据目录的
		// 成员不能以 existing 状态重新加入，必须先移除旧成员再作为新成员加入。
		return fmt.Errorf("local etcd data directory %s does not exist, but a voting member with the same name %s (id %x, peer %s) is still in the cluster: "+
			"run `etcdctl member remove %x` on any master (with the cluster certificates), then rerun join",
			local.DataDir, local.Name, member.ID, member.PeerURL(), member.ID)
	}
	var id uint64
	addedLearner := false
	switch {
	case isMember:
		id = member.ID
		if member.IsLearner {
			c.Reporter().Infof("learner %s (id %x) already exists; continuing to wait for catch-up and promote", local.Name, id)
		} else {
			c.Reporter().Infof("member %s (id %x) is already a voting member; only start and health checks needed", local.Name, id)
		}
	default:
		id, err = cli.AddLearner(ctx, local.Name, local.PeerURLs)
		if err != nil {
			return err
		}
		addedLearner = true
	}
	if addedLearner {
		defer func() {
			if err == nil {
				return
			}
			// ctx 可能已超时/被取消，回滚用独立上下文尽力完成。
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			p.cleanupFailedJoin(cleanupCtx, c, cli, id, local, err)
		}()
	}
	// 重新读取成员列表：learner 已经出现在集群里，--initial-cluster 必须包含它。
	file, content, err := p.expectedArtifact(ctx, c, prov, cli)
	if err != nil {
		return err
	}
	if err := p.startLocal(ctx, c, prov, file, content); err != nil {
		return err
	}
	if err := p.waitHealthyLocal(ctx, c, prov, cli); err != nil {
		return err
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	if isMember && !member.IsLearner {
		c.Reporter().Infof("member %s is already a voting member; promote not needed", local.Name)
		return nil
	}
	return p.waitAndPromote(ctx, c, prov, cli, id, addedLearner)
}

// waitAndPromote 等待 learner 追平后 promote。
// 追平判据：本机 Status.RaftIndex ≥ leader 的 RaftIndex（leader 不可达时用
// 可达成员里最大的 RaftIndex）。轮询是有界的：Timeout/PollInterval 决定最大轮数，
// Sleep 可注入，因此等待不会真正阻塞。
func (p *Phase) waitAndPromote(ctx context.Context, c *phase.Context, prov etcdapi.Provider, cli etcdapi.API, id uint64, addedLearner bool) error {
	local := prov.Local()
	opts := p.pollOptions(c)
	timeout := opts.Timeout
	err := phase.Poll(ctx, opts, func() (bool, error) {
		if members, err := cli.Members(ctx); err == nil {
			if m, ok := etcdapi.MemberByID(members, id); ok && !m.IsLearner {
				c.Reporter().Infof("member %x is already a voting member", id)
				return true, nil
			}
		}
		target, targetErr := p.leaderRaftIndex(ctx, cli, prov)
		if targetErr != nil {
			return false, targetErr
		}
		st, err := cli.Status(ctx, local.ClientURL)
		if err != nil {
			return false, err
		}
		if st.RaftIndex < target {
			c.Reporter().Debugf("waiting for catch-up: local raftIndex=%d, leader=%d", st.RaftIndex, target)
			return false, fmt.Errorf("local raftIndex %d is behind leader %d", st.RaftIndex, target)
		}
		if err := cli.Promote(ctx, id); err != nil {
			return false, err
		}
		c.Reporter().Infof("member %x promoted to voting member (raftIndex=%d)", id, st.RaftIndex)
		return true, nil
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	if addedLearner {
		return fmt.Errorf("timed out waiting for the learner to catch up and be promoted (%s): %w; the learner added by this join has been rolled back (member removed, data directory deleted); "+
			"inspect the RaftIndex gap with etcdctl member list / endpoint status, fix the issue, and rerun join (it will rejoin from scratch as a new learner)",
			timeout, err)
	}
	// 续跑的 join 复用已存在的 learner：defer 不会回滚，数据目录也保留着，
	// 提示必须如实说明，否则运维会误以为需要重新加入。
	return fmt.Errorf("timed out waiting for the existing learner to catch up and be promoted (%s): %w; it was left in place and this node's data directory was kept; "+
		"inspect the RaftIndex gap with etcdctl member list / endpoint status, fix the issue, and rerun join to continue",
		timeout, err)
}

// cleanupFailedJoin 回滚一次失败的 join：停本机 etcd → 删除本次写的数据目录 →
// 从集群移除 learner。
//
// 顺序很重要：先停进程，否则它会在数据目录被删后继续以成员身份运行；数据目录
// 必须在移除成员前删干净，否则下一次 join 以新成员 ID 配旧数据目录启动，
// etcd 无法加入（真机踩过：再次 join 又超时）。任一步失败都只告警并给出手工命令，
// 不覆盖原始错误。
func (p *Phase) cleanupFailedJoin(ctx context.Context, c *phase.Context, cli etcdapi.API, id uint64, local etcdapi.Local, cause error) {
	report := c.Reporter()
	report.Warnf("join failed (%v); rolling back learner %x", cause, id)
	if err := p.services().Action(ctx, local.ServiceName, "stop"); err != nil {
		report.Warnf("rollback: failed to stop %s: %v; run systemctl stop %s manually", local.ServiceName, err, local.ServiceName)
	}
	if err := p.local().RemoveDir(local.DataDir); err != nil {
		report.Warnf("rollback: failed to delete data directory %s: %v; the learner %x was left in the cluster on purpose (removing it now would leave a new member ID with stale WAL data); "+
			"delete the directory manually, then run `etcdctl member remove %x`, and retry join",
			local.DataDir, err, id, id)
		return
	}
	report.Infof("rollback: deleted data directory %s written by this join", local.DataDir)
	if err := cli.RemoveMember(ctx, id); err != nil {
		report.Warnf("rollback: failed to remove learner %x: %v; run etcdctl member remove %x manually and retry", id, err, id)
		return
	}
	report.Infof("rollback: removed incomplete learner %x; fix the cause and rerun join", id)
}

// leaderRaftIndex 返回 leader 当前的 RaftIndex。
// 直接问 leader（Status 的 MemberID == Leader）最准确；leader 不可达时退化为
// “可达成员的最大 RaftIndex”，promote 时若还没追平会在下一轮重试。
func (p *Phase) leaderRaftIndex(ctx context.Context, cli etcdapi.API, prov etcdapi.Provider) (uint64, error) {
	cfg, err := prov.ClientConfig()
	if err != nil {
		return 0, err
	}
	var best uint64
	var lastErr error
	for _, endpoint := range cfg.Endpoints {
		st, err := cli.Status(ctx, endpoint)
		if err != nil {
			lastErr = err
			continue
		}
		if st.Leader != 0 && st.MemberID == st.Leader {
			return st.RaftIndex, nil
		}
		if st.RaftIndex > best {
			best = st.RaftIndex
		}
	}
	if best > 0 {
		return best, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no endpoint reported a leader")
	}
	return 0, fmt.Errorf("failed to read the leader's raftIndex: %w", lastErr)
}
