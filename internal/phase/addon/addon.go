package addon

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/clusterops"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
)

// PhaseName 是 `addon` phase 的名称。
const PhaseName = "addon"

func init() { phase.MustRegister(&Phase{}) }

// component 是一个待应用的附加组件：名字与期望对象。
type component struct {
	name    string
	objects *render.ObjectSet
}

// Phase 应用随附的附加组件。
type Phase struct {
	// Client 是集群凭据；install 在控制面上线后注入。
	Client kubernetes.Interface
	// components 缓存已渲染的组件：Check/Run/DescribeDryRun 可能在同一进程里
	// 连续调用，渲染一次即可。零值表示尚未渲染。
	components []component
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否应该管理集群附加组件。
// 附加组件是集群级资源：由首次 init 建立，之后只有 master 的 repair 参与幂等刷新；
// join 不应用 addon，避免加入者用本地 cluster.yaml 覆盖 CoreDNS。
func (p *Phase) Applies(c *phase.Context) bool {
	return c.IsMaster() && !c.IsJoinNode
}

// client 返回注入的客户端，未注入时回退到 phase context 的客户端。
func (p *Phase) client(c *phase.Context) (kubernetes.Interface, error) {
	if p.Client != nil {
		return p.Client, nil
	}
	client, err := c.KubeClient()
	if err != nil {
		return nil, fmt.Errorf("addon: %w", err)
	}
	return client, nil
}

// enabledComponents 返回需要管理的附加组件（已渲染）。
func (p *Phase) enabledComponents(ctx context.Context, c *phase.Context, client kubernetes.Interface) ([]component, error) {
	if p.components != nil {
		return p.components, nil
	}
	if c.Cluster == nil || c.BOM == nil {
		return nil, fmt.Errorf("addon: cluster configuration or BOM is missing")
	}
	images := map[string]string{}
	for _, name := range []string{constants.ComponentCoreDNS} {
		img, err := c.BOM.Image(name)
		if err != nil {
			return nil, err
		}
		images[name] = img.Reference()
	}
	list, err := clusterops.All(c.Cluster, images)
	if err != nil {
		return nil, err
	}
	comps, err := p.componentsFor(ctx, client, list)
	if err != nil {
		return nil, err
	}
	p.components = comps
	return comps, nil
}

// disabledComponents 返回配置中关闭的 addon（只为删除遗留对象）。
func (p *Phase) disabledComponents(ctx context.Context, c *phase.Context, client kubernetes.Interface) ([]component, error) {
	if c == nil || c.Cluster == nil {
		return nil, nil
	}
	return p.componentsFor(ctx, client, clusterops.Disabled(c.Cluster))
}

// componentsFor 渲染一组 CoreDNS 配置。
func (p *Phase) componentsFor(ctx context.Context, client kubernetes.Interface, list []clusterops.CoreDNS) ([]component, error) {
	out := make([]component, 0, len(list))
	for _, a := range list {
		set, err := a.Objects(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("failed to render %s: %w", a.Name(), err)
		}
		out = append(out, component{name: a.Name(), objects: set})
	}
	return out, nil
}

// Check 报告每个已启用附加组件是否已存在、内容一致且可用；同时检查关闭的
// addon 是否还有遗留对象需要删除。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	client, err := p.client(c)
	if err != nil {
		return false, err
	}
	disabled, err := p.disabledComponents(ctx, c, client)
	if err != nil {
		return false, err
	}
	// CoreDNS 关闭后同样要删除旧对象，否则"关闭"只是不 apply，
	// 旧 Deployment 会继续运行。
	for _, comp := range disabled {
		exists, err := objectsAnyExist(ctx, client, comp)
		if err != nil {
			return false, err
		}
		if exists {
			return false, nil
		}
	}
	list, err := p.enabledComponents(ctx, c, client)
	if err != nil {
		return false, err
	}
	for _, comp := range list {
		// 附加组件是"apply 即收敛"：这里只比较对象是否存在、内容是否与 desired
		// 一致；Deployment 的 ready 是运行状态，由运维/status 观察，不作为
		// phase 的收敛判据——否则 init 会被 CoreDNS 启动时间拖住，
		// 而且修复窗口里每次都要多等一分钟。
		drifted, err := clusterops.CheckAll(ctx, client, comp.objects.Objects())
		if err != nil {
			return false, fmt.Errorf("addon: failed to check objects for %s: %w", comp.name, err)
		}
		if len(drifted) > 0 {
			for _, d := range drifted {
				c.Reporter().Debugf("addon %s: object needs update: %s (%s)", comp.name, d.Ref(), d.Reason)
			}
			return false, nil
		}
	}
	return true, nil
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览将应用的附加组件对象与
// 将删除的已关闭 addon 对象。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	client, err := p.client(c)
	if err != nil {
		return nil, err
	}
	lines := []string{}
	if disabled, err := p.disabledComponents(ctx, c, client); err != nil {
		return nil, err
	} else {
		for _, comp := range disabled {
			exists, err := objectsAnyExist(ctx, client, comp)
			if err != nil {
				return nil, err
			}
			if exists {
				lines = append(lines, fmt.Sprintf("will delete disabled addon %s (%d objects)", comp.name, comp.objects.Len()))
			}
		}
	}
	list, err := p.enabledComponents(ctx, c, client)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return append(lines, "no addons are enabled"), nil
	}
	for _, comp := range list {
		drifted, err := clusterops.CheckAll(ctx, client, comp.objects.Objects())
		if err != nil {
			return nil, fmt.Errorf("addon: failed to check objects for %s: %w", comp.name, err)
		}
		if len(drifted) == 0 {
			lines = append(lines, fmt.Sprintf("addon %s: %d objects are up to date", comp.name, comp.objects.Len()))
			continue
		}
		for _, d := range drifted {
			lines = append(lines, fmt.Sprintf("will apply addon %s object %s (%s)", comp.name, d.Ref(), d.Reason))
		}
	}
	return lines, nil
}

// Run 应用每个已启用的附加组件，并删除已关闭 addon 的遗留对象。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	client, err := p.client(c)
	if err != nil {
		return err
	}
	list, err := p.enabledComponents(ctx, c, client)
	if err != nil {
		return err
	}
	disabled, err := p.disabledComponents(ctx, c, client)
	if err != nil {
		return err
	}
	if err := p.removeDisabled(ctx, client, c, disabled); err != nil {
		return err
	}
	if len(list) == 0 {
		c.Reporter().Debugf("no addons are enabled")
		return nil
	}
	for _, comp := range list {
		for _, obj := range comp.objects.Objects() {
			if _, err := clusterops.Apply(ctx, client, obj); err != nil {
				return fmt.Errorf("failed to apply addon %s object %s: %w", comp.name, obj.Ref(), err)
			}
		}
	}
	c.Reporter().Result(true, "applied %d addons", len(list))
	return nil
}

// objectsAnyExist 报告某个组件的任一对象是否还在集群里。
func objectsAnyExist(ctx context.Context, client kubernetes.Interface, comp component) (bool, error) {
	for _, obj := range comp.objects.Objects() {
		err := clusterops.Exists(ctx, client, obj)
		switch {
		case err == nil:
			return true, nil
		case apierrors.IsNotFound(err):
			continue
		default:
			return false, err
		}
	}
	return false, nil
}

// removeDisabled 删除已关闭 addon 的遗留对象。
// 这些对象属于 kphase 管理，关闭后必须真正移除，否则 Deployment 会继续运行。
func (p *Phase) removeDisabled(ctx context.Context, client kubernetes.Interface, c *phase.Context, disabled []component) error {
	var errs []error
	for _, comp := range disabled {
		failed := false
		for _, obj := range comp.objects.Objects() {
			if err := clusterops.Delete(ctx, client, obj); err != nil {
				// 继续删其它对象，最后把错误聚合返回：本次不能报成功，
				// 否则脚本会以为“关闭”已经生效。
				errs = append(errs, fmt.Errorf("failed to delete disabled addon %s object %s: %w", comp.name, obj.Ref(), err))
				failed = true
				continue
			}
		}
		if !failed {
			c.Reporter().Infof("deleted disabled addon %s", comp.name)
		}
	}
	return errors.Join(errs...)
}
