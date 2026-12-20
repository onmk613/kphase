package kubelet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/waitx"
)

// 引导等待的默认值。
const (
	// DefaultBootstrapTimeout 约束“等到节点上报 Ready”的时间。
	DefaultBootstrapTimeout = 5 * time.Minute
	// DefaultPollInterval 是重新检查节点的间隔。
	DefaultPollInterval = 2 * time.Second
)

// NodeClientFactory 构造 NodeClient；每次轮询都会重试，因为 worker 的
// kubelet.conf 只有在 TLS Bootstrap 完成后才会出现。
type NodeClientFactory func(ctx context.Context) (NodeClient, error)

// WaitOptions 控制 WaitForBootstrap。
type WaitOptions struct {
	// Node 是要等待的节点名。
	Node string
	// Master 跳过等待 kubelet.conf：master 的 kubelet.conf 由 kubeconfig
	// 阶段直签，TLS Bootstrap 只发生在 worker 上。
	Master bool
	// Paths 解析 kubeconfig 路径。
	Paths constants.Paths
	// NodeClient 是（可重试的）客户端工厂。
	NodeClient NodeClientFactory
	// Health 探测 kubelet 健康端点；它只用于丰富错误信息与诊断，
	// 是否就绪由 Node Ready 决定。
	Health controlplane.HealthChecker
	// Timeout 约束整个等待过程；为零时使用 DefaultBootstrapTimeout。
	Timeout time.Duration
	// PollInterval 是轮询周期；为零时使用 DefaultPollInterval。
	PollInterval time.Duration
	// Sleep 可注入；为 nil 时使用 time.Sleep。
	Sleep func(time.Duration)
	// Now 是计算截止时间所用的时钟；为 nil 时使用 time.Now。
	Now func() time.Time
	// Report 接收进度消息。
	Report func(string, ...any)
	// LocalOnly 只等待本机 kubelet healthz 端点。
	// master 上 kubelet 在 control-plane 之后启动，apiserver 已存在；注册与标签
	// 由 mark-control-plane phase 等待并确认，因此这里仍只等本机 healthz。
	LocalOnly bool
}

// KubeletHealthCheck 返回 kubelet healthz 探针（附录 A：127.0.0.1:10248）。
func KubeletHealthCheck() controlplane.HealthCheck {
	return controlplane.ComponentHealth(controlplane.ComponentKubelet, 0)
}

func (o *WaitOptions) defaults() {
	if o.Timeout <= 0 {
		o.Timeout = DefaultBootstrapTimeout
	}
	if o.PollInterval <= 0 {
		o.PollInterval = DefaultPollInterval
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Report == nil {
		o.Report = func(string, ...any) {}
	}
	if o.Health == nil {
		o.Health = controlplane.NewHTTPChecker()
	}
}

// WaitForBootstrap 等待节点加入并进入 Ready。
// worker：先等 kubelet.conf（kubelet 用 bootstrap-kubeconfig 换来的正式凭据）
// 出现，再等 Node Ready；master：kubelet.conf 由 kubeconfig 阶段直签，只等
// 本机 healthz。轮询本身走 internal/util/waitx（唯一的等待实现）；这里只负责
// 一次性提示“正在等待”和面向运维的超时文案。
func WaitForBootstrap(ctx context.Context, opts WaitOptions) error {
	opts.defaults()
	waitingLogged := false
	var lastErr error
	err := waitx.Poll(ctx, waitx.Options{
		Timeout: opts.Timeout, Interval: opts.PollInterval, Sleep: opts.Sleep, Clock: opts.Now,
	}, func() (bool, error) {
		ready, err := readyOnce(ctx, opts)
		if err == nil && ready {
			if opts.LocalOnly {
				opts.Report("kubelet is running on this host (%s passed)", KubeletHealthCheck().URL())
			} else {
				opts.Report("node %s is Ready", opts.Node)
			}
			return true, nil
		}
		if err != nil {
			lastErr = err
		}
		if !waitingLogged {
			if opts.LocalOnly {
				opts.Report("waiting for local kubelet health (up to %s)", opts.Timeout)
			} else {
				opts.Report("waiting for node %s to be Ready (up to %s)", opts.Node, opts.Timeout)
			}
			waitingLogged = true
		}
		return false, err
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return bootstrapTimeoutError(ctx, opts, lastErr)
}

// readyOnce 执行一次就绪检查。
func readyOnce(ctx context.Context, opts WaitOptions) (bool, error) {
	if opts.LocalOnly {
		if err := healthDiagnostic(ctx, opts); err != nil {
			return false, err
		}
		return true, nil
	}
	if !opts.Master {
		conf := opts.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
		if !fsutil.FileExists(conf) {
			return false, fmt.Errorf("waiting for %s to appear (kubelet is exchanging bootstrap-kubeconfig for its credentials)", conf)
		}
	}
	if opts.NodeClient == nil {
		return false, fmt.Errorf("no Kubernetes client configured; cannot determine whether node %s is Ready", opts.Node)
	}
	client, err := opts.NodeClient(ctx)
	if err != nil {
		return false, err
	}
	if client == nil {
		return false, fmt.Errorf("cannot obtain Kubernetes client; cannot determine whether node %s is Ready", opts.Node)
	}
	ready, err := client.NodeReady(ctx, opts.Node)
	if err != nil {
		return false, err
	}
	if !ready {
		return false, healthDiagnostic(ctx, opts)
	}
	return true, nil
}

// healthDiagnostic 探测 kubelet 健康端点，并把失败转换为面向运维人员的消息
// （端点有应答或没有失败时返回 nil）。
func healthDiagnostic(ctx context.Context, opts WaitOptions) error {
	if opts.Health == nil {
		return nil
	}
	h := KubeletHealthCheck()
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := opts.Health.Check(reqCtx, h); err != nil {
		return fmt.Errorf("kubelet health endpoint %s is unavailable: %w", h.URL(), err)
	}
	return nil
}

// bootstrapTimeoutError 构造面向运维人员的超时错误。
func bootstrapTimeoutError(ctx context.Context, opts WaitOptions, last error) error {
	h := KubeletHealthCheck()
	var b strings.Builder
	fmt.Fprintf(&b, "kubelet not ready: node %s did not report Ready within %s (health endpoint %s)", opts.Node, opts.Timeout, h.URL())
	if last != nil {
		fmt.Fprintf(&b, "; last check: %v", last)
	}
	// readyOnce 已经在“未 Ready”时附带过健康探测结果，避免重复探测。
	if last == nil || !strings.Contains(last.Error(), h.URL()) {
		if diag := healthDiagnostic(ctx, opts); diag != nil {
			fmt.Fprintf(&b, "; %v", diag)
		}
	}
	b.WriteString(". Confirm the node's bootstrap token is approved (kubectl get csr), the Node object is registered, and the kubelet version matches the BOM; check logs with `journalctl -u kubelet`")
	return errors.New(b.String())
}
