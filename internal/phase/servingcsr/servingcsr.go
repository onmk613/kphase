// Package servingcsr 审批 kubelet serving CSR。
//
// 混合节点（[master, worker]）在 kubelet phase 中完成审批；纯控制面 master
// 没有 kubelet phase，因此单独提供这个 master 侧 phase，复用同一套
// ApproveServingCSRs 校验与审批实现。它只需要 admin.conf，不依赖本机 Node。
package servingcsr

import (
	"context"
	"fmt"

	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/phase"
)

// PhaseName 是 `serving-csr` phase 的名称。
const PhaseName = "serving-csr"

func init() { phase.MustRegister(&Phase{}) }

// Phase 在纯控制面 master 上审批集群中积压的 kubelet serving CSR。
type Phase struct {
	// NodeClient 用于审批；为 nil 时使用 admin.conf 构造 client-go 实现。
	// 测试可以注入假实现。
	NodeClient kubeletpkg.NodeClient
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 表示本 phase 只负责纯控制面 master。混合 master 由 kubelet phase
// 在等待本机 serving 证书时一并审批，避免同一项工作在两处重复执行。
func (p *Phase) Applies(c *phase.Context) bool {
	host, ok := c.Self()
	return ok && host.IsMaster() && !host.IsWorker()
}

func (p *Phase) client(c *phase.Context) (kubeletpkg.NodeClient, error) {
	if p.NodeClient != nil {
		return p.NodeClient, nil
	}
	client, err := c.KubeClient()
	if err != nil {
		return nil, fmt.Errorf("serving-csr: %w", err)
	}
	nc := kubeletpkg.NewNodeClient(client, "")
	// 纯 master 持有 admin.conf，具备审批权限：审批全集群积压的 serving CSR。
	nc.Node = ""
	if c.Cluster != nil {
		nc.ServiceCIDR = c.Cluster.Cluster.Network.ServiceCIDR
	}
	return nc, nil
}

// Check 报告集群中是否已经没有待裁决的 kubelet serving CSR。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	nc, err := p.client(c)
	if err != nil {
		return false, err
	}
	pending, err := nc.PendingServingCSRs(ctx)
	if err != nil {
		return false, fmt.Errorf("serving-csr: %w", err)
	}
	if pending > 0 {
		c.Reporter().Debugf("%d kubelet serving CSR(s) are awaiting approval", pending)
	}
	return pending == 0, nil
}

// Run 校验并审批当前所有待裁决的 kubelet serving CSR。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	nc, err := p.client(c)
	if err != nil {
		return err
	}
	approved, rejected, err := nc.ApproveServingCSRs(ctx)
	if err != nil {
		return fmt.Errorf("serving-csr: %w", err)
	}
	report := c.Reporter()
	if approved > 0 {
		report.Infof("approved %d kubelet serving CSRs", approved)
	}
	for _, r := range rejected {
		report.Warnf("kubelet serving CSR failed validation and was not approved: %s; inspect it and approve with `kubectl certificate approve`", r)
	}
	pending, err := nc.PendingServingCSRs(ctx)
	if err != nil {
		return fmt.Errorf("serving-csr: %w", err)
	}
	if pending > 0 {
		report.Warnf("%d kubelet serving CSR(s) are still pending; fix the rejection reasons or approve them manually with `kubectl certificate approve`, then rerun `kphase node repair --only serving-csr`", pending)
	}
	return nil
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览待审批数量。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	nc, err := p.client(c)
	if err != nil {
		return nil, err
	}
	pending, err := nc.PendingServingCSRs(ctx)
	if err != nil {
		return nil, fmt.Errorf("serving-csr: %w", err)
	}
	if pending == 0 {
		return []string{"no pending kubelet serving CSRs; nothing to approve"}, nil
	}
	return []string{fmt.Sprintf("will validate and approve %d pending kubelet serving CSR(s)", pending)}, nil
}
