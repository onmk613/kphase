package ocilayout

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// parsePlatform 把 "linux/amd64" 转换成 v1.Platform。
func parsePlatform(s string) (*v1.Platform, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("ocilayout: invalid platform %q; expected os/arch or os/arch/variant", s)
	}
	p := &v1.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) > 2 {
		p.Variant = parts[2]
	}
	if len(parts) > 3 {
		return nil, fmt.Errorf("ocilayout: invalid platform %q: too many segments", s)
	}
	return p, nil
}

// SaveImages 拉取 refs 并写入 OCI layout。
// layout 里已经有同一 ref + 平台的条目时跳过，不重复拉取、也不重复追加：
// 以前每次运行都会把 index 撑大一圈，`ctr images import` 会越来越慢。
// 没有记录 platform 的旧条目按"任意平台"处理，与 SelectForPlatform
// 的保留策略一致。
func SaveImages(ctx context.Context, refs []string, dir string, platform string) error {
	if dir == "" {
		return fmt.Errorf("ocilayout: OCI layout directory is empty")
	}
	plat, err := parsePlatform(platform)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return fmt.Errorf("ocilayout: failed to create directory %s: %w", filepath.Dir(dir), err)
	}
	// 目标已存在时增量写入，否则从空 index 开始（layout 会自行创建目录）。
	var lp layout.Path
	if _, err := os.Stat(filepath.Join(dir, LayoutFile)); err == nil {
		lp, err = layout.FromPath(dir)
		if err != nil {
			return fmt.Errorf("ocilayout: failed to open existing OCI layout %s: %w", dir, err)
		}
	} else {
		lp, err = layout.Write(dir, empty.Index)
		if err != nil {
			return fmt.Errorf("ocilayout: failed to create OCI layout %s: %w", dir, err)
		}
	}
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		present, err := hasImage(lp, ref, plat)
		if err != nil {
			return err
		}
		if present {
			continue
		}
		if err := saveOne(ctx, lp, ref, plat); err != nil {
			return err
		}
	}
	return nil
}

// hasImage 报告 layout 的 index 里是否已有该引用（且平台匹配）的镜像条目。
func hasImage(lp layout.Path, ref string, plat *v1.Platform) (bool, error) {
	idx, err := lp.ImageIndex()
	if err != nil {
		return false, fmt.Errorf("ocilayout: failed to read OCI layout index: %w", err)
	}
	manifest, err := idx.IndexManifest()
	if err != nil {
		return false, fmt.Errorf("ocilayout: failed to parse OCI layout index: %w", err)
	}
	for _, d := range manifest.Manifests {
		if d.Annotations[RefNameAnnotation] != ref {
			continue
		}
		if plat == nil || d.Platform == nil {
			return true, nil
		}
		// 比较 os/arch；请求没有指定 variant 时忽略条目 variant（linux/arm64
		// 与 linux/arm64/v8 视为同一平台），与 PlatformMatches 和
		// SelectForPlatform 的口径一致，避免每次 pack 都重复拉取同一镜像。
		if d.Platform.OS == plat.OS && d.Platform.Architecture == plat.Architecture &&
			(plat.Variant == "" || d.Platform.Variant == plat.Variant) {
			return true, nil
		}
	}
	return false, nil
}

// saveOne 拉取一个镜像并追加到 layout，同时记录它的引用。
func saveOne(ctx context.Context, lp layout.Path, ref string, plat *v1.Platform) error {
	r, err := name.ParseReference(ref)
	if err != nil {
		return fmt.Errorf("ocilayout: invalid image reference %q: %w", ref, err)
	}
	opts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithAuthFromKeychain(authn.DefaultKeychain),
	}
	if plat != nil {
		opts = append(opts, remote.WithPlatform(*plat))
	}
	img, err := remote.Image(r, opts...)
	if err != nil {
		return fmt.Errorf("ocilayout: failed to pull image %s: %w", ref, err)
	}
	descOpts := []layout.Option{layout.WithAnnotations(map[string]string{RefNameAnnotation: ref})}
	if plat != nil {
		// 显式记录平台，避免依赖 remote 推断（多平台 tag 时 index 里需要它）。
		descOpts = append(descOpts, layout.WithPlatform(*plat))
	}
	if err := lp.AppendImage(img, descOpts...); err != nil {
		return fmt.Errorf("ocilayout: failed to write image %s to OCI layout: %w", ref, err)
	}
	return nil
}

// Summary 汇总 OCI layout 里的镜像：只取镜像 manifest，引用优先用
// RefNameAnnotation 注解，缺失时退化为摘要；同一引用的多个平台条目合并为一条，
// 结果按引用排序。
func Summary(dir string) ([]IndexEntry, error) {
	entries, err := ReadIndex(dir)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]int, len(entries))
	out := make([]IndexEntry, 0, len(entries))
	for _, e := range entries {
		if i, ok := seen[e.Reference]; ok {
			if out[i].Platform == "" {
				out[i].Platform = e.Platform
			}
			if out[i].Digest == "" {
				out[i].Digest = e.Digest
			}
			continue
		}
		seen[e.Reference] = len(out)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Reference < out[j].Reference })
	return out, nil
}
