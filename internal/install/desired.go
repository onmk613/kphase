package install

import (
	"github.com/onmk613/kphase/internal/render"
)

// Build 生成一个节点完整的本机期望状态。
func buildDesired(c *render.Context) (*render.Spec, error) {
	return render.Render(c, render.DefaultBuilders()...)
}
