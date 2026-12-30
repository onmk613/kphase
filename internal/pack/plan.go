package pack

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Plan 是 `bundle pack --dry-run` 的只读计划：不联网、不写盘，只回答
// “这次打包会用到哪些组件/镜像、哪些命中缓存、最终写到哪里”。
type Plan struct {
	Release       string          `json:"release"`
	OS            string          `json:"os"`
	Archs         []string        `json:"archs"`
	OutDir        string          `json:"outDir"`
	CacheRoot     string          `json:"cacheRoot"`
	IncludeImages bool            `json:"includeImages"`
	Offline       bool            `json:"offline"`
	Refresh       bool            `json:"refresh"`
	Components    []ComponentPlan `json:"components"`
	Images        []ImagePlan     `json:"images,omitempty"`
	Archives      []string        `json:"archives"`
}

// ComponentPlan 是一个组件在某个架构下的缓存状态。
type ComponentPlan struct {
	Arch     string `json:"arch"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Version  string `json:"version"`
	Source   string `json:"source"`
	Action   string `json:"action"` // cache | download | refresh
}

// ImagePlan 是一条镜像在当前 OCI layout 下的状态。
type ImagePlan struct {
	Arch      string `json:"arch"`
	Reference string `json:"reference"`
	Action    string `json:"action"` // present | pull
}

// PlanPack 计算一次打包会做什么，不产生任何副作用。
//
// 与 Run 共用 resolvePackOptions 的架构/互斥/目录边界校验，因此 --dry-run
// 能提前发现 --offline 缺物料、--out-dir 与缓存目录互相包含这类失败。
func PlanPack(opts Options) (*Plan, error) {
	r, err := resolvePackOptions(opts, true)
	if err != nil {
		return nil, err
	}
	plan := &Plan{
		Release:       r.bom.Release,
		OS:            r.osName,
		Archs:         append([]string(nil), r.arches...),
		OutDir:        r.outDir,
		CacheRoot:     r.cacheRoot,
		IncludeImages: r.IncludeImages,
		Offline:       r.Offline,
		Refresh:       r.Refresh,
	}
	refs := imageRefs(r.bom)
	for _, arch := range r.arches {
		platform := r.osName + "/" + arch
		if err := planComponents(r, plan, arch); err != nil {
			return nil, err
		}
		if r.IncludeImages {
			if err := planImages(r, plan, arch, platform, refs); err != nil {
				return nil, err
			}
		}
		key, err := material.Key(r.bom, r.osName, arch)
		if err != nil {
			return nil, err
		}
		plan.Archives = append(plan.Archives,
			filepath.Join(r.outDir, artifact.ArchiveName(key, r.osName, arch, r.IncludeImages)))
	}
	sort.Slice(plan.Components, func(i, j int) bool {
		if plan.Components[i].Arch != plan.Components[j].Arch {
			return plan.Components[i].Arch < plan.Components[j].Arch
		}
		return plan.Components[i].Name < plan.Components[j].Name
	})
	sort.Slice(plan.Images, func(i, j int) bool {
		if plan.Images[i].Arch != plan.Images[j].Arch {
			return plan.Images[i].Arch < plan.Images[j].Arch
		}
		return plan.Images[i].Reference < plan.Images[j].Reference
	})
	return plan, nil
}

// planComponents 追加一个架构下每个组件的缓存状态。
func planComponents(r *resolvedOptions, plan *Plan, arch string) error {
	sourceCounts, err := sharedSourceCounts(r.bom, arch)
	if err != nil {
		return err
	}
	for _, name := range r.bom.Names() {
		c := r.bom.Components[name]
		if c.Source == "" || len(c.Binaries) == 0 {
			continue
		}
		src, err := r.bom.SourceURL(name, arch)
		if err != nil {
			return err
		}
		shared := sourceCounts[src] > 1
		cached, err := CachePathForSource(plan.CacheRoot, name, c.Version, arch, src, shared)
		if err != nil {
			return err
		}
		action, err := componentAction(r, name, cached)
		if err != nil {
			return err
		}
		plan.Components = append(plan.Components, ComponentPlan{
			Arch: arch, Name: name, Category: c.Category, Version: c.Version,
			Source: src, Action: action,
		})
	}
	return nil
}

// componentAction 返回组件的缓存动作：refresh / cache / download，offline 缺
// 缓存时直接报错。
func componentAction(r *resolvedOptions, name, cached string) (string, error) {
	switch {
	case r.Refresh:
		return "refresh", nil
	case fsutil.FileExists(cached):
		return "cache", nil
	case r.Offline:
		return "", fmt.Errorf("%w: component %s cache file %s does not exist; --offline will not download",
			ErrMaterialMissing, name, cached)
	default:
		return "download", nil
	}
}

// planImages 追加一个平台下每条镜像在 OCI layout 中的状态。
func planImages(r *resolvedOptions, plan *Plan, arch, platform string, refs []string) error {
	missing := missingImageRefs(r.imgDir, refs, platform)
	missingSet := make(map[string]bool, len(missing))
	for _, ref := range missing {
		missingSet[ref] = true
	}
	if (r.Offline || !r.FetchImages) && len(missing) > 0 {
		return fmt.Errorf(
			"OCI layout %s is missing %d of the %s images and the current mode will not pull them (%s): run pack online or complete the layout first",
			r.imgDir, len(missing), platform, strings.Join(missing, ", "))
	}
	for _, img := range r.bom.Images() {
		action := "present"
		if missingSet[img.Ref] {
			action = "pull"
		}
		plan.Images = append(plan.Images, ImagePlan{
			Arch: arch, Reference: img.Ref, Action: action,
		})
	}
	return nil
}
