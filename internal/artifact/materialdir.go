package artifact

import (
	"fmt"
	"os"
	"path/filepath"
)

// VariantDirName 返回物料目录里区分平台与变体的子目录名：<os>-<arch>[-lite]。
//
// 物料身份（material key）只标识内容：官方默认物料 v<k8s>-kp.<N> 在同一物料
// 线的所有修订、所有架构下都是同一个 key。目录必须在 key 之下再区分架构与
// 是否携带镜像，否则多架构物料会互相覆盖，lite 包也会覆盖完整包。
func VariantDirName(osName, arch string, images bool) string {
	suffix := ""
	if !images {
		suffix = "-lite"
	}
	return fmt.Sprintf("%s-%s%s", osName, arch, suffix)
}

// MaterialDir 返回某个物料变体的规范目录：
// <artifactsRoot>/<materialKey>/<os>-<arch>[-lite]。
func MaterialDir(artifactsRoot, materialKey, osName, arch string, images bool) string {
	return filepath.Join(artifactsRoot, materialKey, VariantDirName(osName, arch, images))
}

// ResolveMaterialDir 在 artifact store 里定位一个物料的已导入目录。
// 先在 <materialKey>/ 下按平台精确匹配（优先完整包、其次轻量包）；同目录下
// 只有另一种架构（测试或迁移遗留）时退回扫描，优先非 lite。节点上正常只有
// 本机架构的一份。
func ResolveMaterialDir(artifactsRoot, materialKey, osName, arch string) string {
	for _, images := range []bool{true, false} {
		dir := MaterialDir(artifactsRoot, materialKey, osName, arch, images)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}
	base := filepath.Join(artifactsRoot, materialKey)
	// 兼容直接放在 <materialKey>/ 下的平铺物料（旧布局或手工放置的物料）。
	if _, err := os.Stat(filepath.Join(base, MetaName)); err == nil {
		return base
	}
	if info, err := os.Stat(filepath.Join(base, DirBin)); err == nil && info.IsDir() {
		return base
	}
	entries, err := os.ReadDir(base)
	if err == nil {
		var liteFallback string
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if len(name) < 5 || name[len(name)-5:] != "-lite" {
				return filepath.Join(base, name)
			}
			liteFallback = filepath.Join(base, name)
		}
		if liteFallback != "" {
			return liteFallback
		}
	}
	return MaterialDir(artifactsRoot, materialKey, osName, arch, true)
}
