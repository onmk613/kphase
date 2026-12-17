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
		return fmt.Errorf("本机 %q 在配置里不是 etcd 成员（%s）：本地 etcd 需要 master 角色", local.Name, prov.Form())
	}
	if !configuredMember(prov, local.Name) &&
		(local.Name != c.NodeName() || !configuredMember(prov, c.ConfigName())) {
		return fmt.Errorf("本机 %q 不在集群配置声明的 etcd 成员里（%v）：先在 cluster.yaml 的 cluster.hosts 里加入该节点并下发新配置，再执行 etcd join",
			local.Name, prov.ConfiguredNames())
	}
	cli, err := p.client(c, prov)
	if err != nil {
		return err
	}
	defer cli.Close()
	members, err := cli.Members(ctx)
	if err != nil {
		return fmt.Errorf("%w；加入前必须能从已有成员读取集群状态（先在任一 master 上用 etcdctl（带集群证书）执行 endpoint health）", err)
	}
	member, isMember, err := etcdapi.FindMember(members, local.Name, local.PeerURLs)
	if err != nil {
		return err
	}
	if isMember && !member.IsLearner && !p.dataInitialized(prov) {
		// 投票成员还在集群里，但本机数据目录没了（重装/手工删除）：空数据目录的
		// 成员不能以 existing 状态重新加入，必须先移除旧成员再作为新成员加入。
		return fmt.Errorf("本机 etcd 数据目录 %s 不存在，但集群里仍有同名投票成员 %s（id %x，peer %s）："+
			"请先在任一 master 上执行 `etcdctl member remove %x`（带集群证书），再重新执行 join",
			local.DataDir, local.Name, member.ID, member.PeerURL(), member.ID)
	}
	var id uint64
	addedLearner := false
	switch {
	case isMember:
		id = member.ID
		if member.IsLearner {
			c.Reporter().Infof("learner %s（id %x）已存在，继续等待追平并 promote", local.Name, id)
		} else {
			c.Reporter().Infof("成员 %s（id %x）已是投票成员，只做启动与健康检查", local.Name, id)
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
		c.Reporter().Infof("成员 %s 已经是投票成员，无需 promote", local.Name)
		return nil
	}
	return p.waitAndPromote(ctx, c, prov, cli, id)
}

// waitAndPromote 等待 learner 追平后 promote。
// 追平判据：本机 Status.RaftIndex ≥ leader 的 RaftIndex（leader 不可达时用
// 可达成员里最大的 RaftIndex）。轮询是有界的：Timeout/PollInterval 决定最大轮数，
// Sleep 可注入，因此等待不会真正阻塞。
func (p *Phase) waitAndPromote(ctx context.Context, c *phase.Context, prov etcdapi.Provider, cli etcdapi.API, id uint64) error {
	local := prov.Local()
	opts := p.pollOptions(c)
	timeout := opts.Timeout
	err := phase.Poll(ctx, opts, func() (bool, error) {
		if members, err := cli.Members(ctx); err == nil {
			if m, ok := etcdapi.MemberByID(members, id); ok && !m.IsLearner {
				c.Reporter().Infof("成员 %x 已是投票成员", id)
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
			c.Reporter().Debugf("等待追平：本机 raftIndex=%d，leader=%d", st.RaftIndex, target)
			return false, fmt.Errorf("本机 raftIndex %d 落后 leader %d", st.RaftIndex, target)
		}
		if err := cli.Promote(ctx, id); err != nil {
			return false, err
		}
		c.Reporter().Infof("成员 %x 已 promote 为投票成员（raftIndex=%d）", id, st.RaftIndex)
		return true, nil
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("等待 learner 追平并 promote 超时（%s）：%w；本次加入的 learner 已回滚（成员已移除、数据目录已删除），"+
		"用 etcdctl member list / endpoint status 查看 RaftIndex 差距并修复后重新执行 join（会作为新 learner 从头加入）",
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
	report.Warnf("join 失败（%v），开始回滚 learner %x", cause, id)
	if err := p.services().Action(ctx, local.ServiceName, "stop"); err != nil {
		report.Warnf("回滚：停止 %s 失败：%v；请手工执行 systemctl stop %s", local.ServiceName, err, local.ServiceName)
	}
	if err := p.local().RemoveDir(local.DataDir); err != nil {
		report.Warnf("回滚：删除数据目录 %s 失败：%v；请手工删除后再重试", local.DataDir, err)
	} else {
		report.Infof("回滚：已删除本次 join 写入的数据目录 %s", local.DataDir)
	}
	if err := cli.RemoveMember(ctx, id); err != nil {
		report.Warnf("回滚：移除 learner %x 失败：%v；请手工执行 etcdctl member remove %x 后再重试", id, err, id)
		return
	}
	report.Infof("回滚：已移除未完成的 learner %x；修复原因后重新执行 join", id)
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
		lastErr = errors.New("所有 endpoint 都没有报告 leader")
	}
	return 0, fmt.Errorf("无法读取 leader 的 raftIndex：%w", lastErr)
}
