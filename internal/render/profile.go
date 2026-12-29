package render

import (
	"github.com/onmk613/kphase/internal/profile"
)

// LoadProfile 加载内嵌的组件 profile。
// 内嵌 profile 不依赖 BOM（只支持二进制部署，不随 Kubernetes 小版本分目录），
// 因此这里不需要完整的 Context；网络与 kube-vip 渲染器共用这一份入口，
// 避免各写一份守卫。缺少 BOM 的错误由真正用到 BOM 的 Image()/CommonData 报出。
func LoadProfile(_ *Context) (*profile.Profile, error) {
	return profile.Load()
}
