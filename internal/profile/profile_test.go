package profile_test

import (
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/profile"
)

// TestLoadBase 检查唯一基线的组件集合与关键模板。
func TestLoadBase(t *testing.T) {
	p := load(t)
	for _, name := range []string{
		constants.ComponentAPIServer, constants.ComponentControllerManager,
		constants.ComponentScheduler, constants.ComponentEtcd, constants.ComponentKubelet,
		constants.ComponentKubeRouter, constants.ComponentLocalProxy,
	} {
		if _, err := p.Component(name); err != nil {
			t.Errorf("缺少组件 %s: %v", name, err)
		}
	}
	if _, err := p.Component("not-a-component"); err == nil {
		t.Error("未知组件不应出现在 profile 中")
	}
	for _, name := range []string{
		"apiserver.flags", "kubelet.config",
		profile.TmplKubeRouterPodspec, profile.TmplLocalProxyConfig,
	} {
		if _, err := p.Template(name); err != nil {
			t.Errorf("缺少模板 %s: %v", name, err)
		}
	}
}
