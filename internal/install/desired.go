package install

import (
	"fmt"

	"github.com/onmk613/kphase/internal/loadbalancer"
	"github.com/onmk613/kphase/internal/render"
)

// Build 生成一个节点完整的本机期望状态。
func buildDesired(c *render.Context) (*render.Spec, error) {
	spec, err := render.Render(c, render.DefaultBuilders()...)
	if err != nil {
		return nil, err
	}
	if c == nil || c.Host == nil || !c.Host.IsWorker() {
		return spec, nil
	}
	lbPlan, err := loadbalancer.Build(c)
	if err != nil {
		return nil, fmt.Errorf("desired: failed to render local proxy: %w", err)
	}
	for _, f := range lbPlan.Files {
		mergeFile(spec, f)
	}
	spec.Sort()
	return spec, nil
}

// mergeFile 追加文件；同路径已存在时保留先写入的内容（loadbalancer.Build 与
// DefaultBuilders 不应出现同路径，出现时由 Validate 兜底报错）。
func mergeFile(spec *render.Spec, f render.File) {
	if _, ok := spec.Find(f.Path); ok {
		return
	}
	spec.Add(f)
}
