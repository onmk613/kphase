package etcdhealth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/phase"
)

// PhaseName 是 `etcd-health` phase 的名称。
const PhaseName = "etcd-health"

func init() { phase.MustRegister(&Phase{}) }

// Phase 检查外部 etcd 集群健康。
type Phase struct {
	// Timeout 是单次健康检查的上限；<=0 使用 DefaultTimeout。
	Timeout time.Duration
}

// DefaultTimeout 是健康检查的默认超时。
const DefaultTimeout = 30 * time.Second

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 实现 phase.Phase：只对 external etcd 的 master 生效。
func (p *Phase) Applies(c *phase.Context) bool {
	return c.Cluster != nil && c.IsMaster() && c.Cluster.ControlPlane.Etcd.IsExternal()
}

// Check 报告 etcd 是否已经健康。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	if err := p.check(ctx, c); err != nil {
		c.Reporter().Debugf("etcd-health check has not passed yet: %v", err)
		return false, nil
	}
	return true, nil
}

// Run 检查 etcd 健康，不健康即返回错误。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	return p.check(ctx, c)
}

func (p *Phase) check(ctx context.Context, c *phase.Context) error {
	if c.Cluster == nil {
		return fmt.Errorf("etcd-health: cluster configuration is missing")
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client, err := clientFor(c)
	if err != nil {
		return fmt.Errorf("external etcd health check could not create a client (check external.caFile/certFile/keyFile and endpoints): %w", err)
	}
	return checkHealth(ctx, c, client)
}

// checkHealth 用给定客户端执行健康检查并写出结论。
func checkHealth(ctx context.Context, c *phase.Context, client etcd.API) error {
	defer func() { _ = client.Close() }()
	healths, err := client.Health(ctx)
	if err != nil {
		return fmt.Errorf("external etcd is unhealthy: failed to read member/status: %w", err)
	}
	if len(healths) == 0 {
		return fmt.Errorf("external etcd is unhealthy: no endpoints to check")
	}
	healthy := 0
	var bad []string
	for _, h := range healths {
		if h.Healthy {
			healthy++
			continue
		}
		msg := h.Endpoint
		if h.Error != "" {
			msg += ": " + h.Error
		}
		bad = append(bad, msg)
	}
	if need := etcd.Quorum(len(healths)); healthy < need {
		return fmt.Errorf("external etcd is unavailable; refusing to start the control plane: %d/%d endpoints reachable, quorum is %d (unreachable: %s)",
			healthy, len(healths), need, strings.Join(bad, "; "))
	}
	if len(bad) > 0 {
		c.Reporter().Warnf("external etcd has %d unreachable endpoints, but quorum is still available (%d/%d): %s", len(bad), healthy, len(healths), strings.Join(bad, "; "))
		return nil
	}
	c.Reporter().Infof("external etcd is healthy: all %d endpoints passed", len(healths))
	return nil
}

// clientFor 按集群配置构造 etcd 客户端。
func clientFor(c *phase.Context) (etcd.API, error) {
	host, _ := c.Self()
	prov, err := etcd.NewProvider(c.Cluster, host, c.Paths, c.NodeName())
	if err != nil {
		return nil, err
	}
	cfg, err := prov.ClientConfig()
	if err != nil {
		return nil, err
	}
	cfg.Report = c.Reporter()
	return etcd.New(cfg)
}
