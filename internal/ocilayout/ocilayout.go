package ocilayout

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/jsonx"
)

// OCI layout 的格式常量。
const (
	// LayoutFile 是 layout 标记文件（"imageLayoutVersion": "1.0.0"）。
	LayoutFile = "oci-layout"
	// indexFile 是 layout 的镜像索引（index.json）。
	indexFile = "index.json"
	// RefNameAnnotation 携带 index 条目的镜像引用。
	RefNameAnnotation = "org.opencontainers.image.ref.name"
)

const (
	ociImageManifestMediaType    = "application/vnd.oci.image.manifest.v1+json"
	dockerImageManifestMediaType = "application/vnd.docker.distribution.manifest.v2+json"
)

// Importer 把磁盘上的 OCI layout 中的镜像导入容器运行时。
// 本包不依赖任何运行时：containerd/ctr 的实现属于另一个包，通过这个接口注入。
type Importer interface {
	// Import 把 refs（为空时是 layout 中的全部镜像）从 layoutDir 导入 dst 标识的运行时。
	Import(ctx context.Context, layoutDir string, refs []string) error
}

// IndexEntry 是 OCI layout index.json 里的一条镜像 manifest 记录。
type IndexEntry struct {
	Reference string `json:"reference"`
	Digest    string `json:"digest"`
	Platform  string `json:"platform,omitempty"`
}

type ociPlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant"`
}

// ReadIndex 解析 <dir>/index.json，只返回可导入的镜像 manifest，
// 按 reference/platform 排序；ref.name 缺失时引用退化为摘要。
func ReadIndex(dir string) ([]IndexEntry, error) {
	data, err := os.ReadFile(filepath.Join(dir, indexFile))
	if err != nil {
		return nil, fmt.Errorf("ocilayout: failed to read index of %s: %w", dir, err)
	}
	var index struct {
		Manifests []struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Platform    *ociPlatform      `json:"platform"`
			Annotations map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	if err := jsonx.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("ocilayout: failed to parse index of %s: %w", dir, err)
	}
	out := make([]IndexEntry, 0, len(index.Manifests))
	for _, d := range index.Manifests {
		// index / attestation 条目不是可导入的镜像。
		if d.MediaType != ociImageManifestMediaType && d.MediaType != dockerImageManifestMediaType {
			continue
		}
		ref := d.Annotations[RefNameAnnotation]
		if ref == "" {
			ref = d.Digest
		}
		if ref == "" {
			continue
		}
		out = append(out, IndexEntry{
			Reference: ref,
			Digest:    d.Digest,
			Platform:  platformString(d.Platform),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Reference != out[j].Reference {
			return out[i].Reference < out[j].Reference
		}
		return out[i].Platform < out[j].Platform
	})
	return out, nil
}

// References 列出 OCI layout 中记录的镜像引用。
// 结果去重且排序；缺少 ref.name 注解时退化为摘要引用；只返回镜像 manifest。
func References(dir string) ([]string, error) {
	entries, err := ReadIndex(dir)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(entries))
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if seen[e.Reference] {
			continue
		}
		seen[e.Reference] = true
		out = append(out, e.Reference)
	}
	sort.Strings(out)
	return out, nil
}

// platformString 把 index 条目里的 platform 渲染成 "os/arch[/variant]"。
func platformString(p *ociPlatform) string {
	if p == nil || p.OS == "" || p.Architecture == "" {
		return ""
	}
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// PlatformMatches 报告 index 条目记录的 platform（os/arch[/variant]）是否
// 满足请求的 platform（os/arch[/variant]）。
// 请求不带 variant 时（pack 的 --arch 只给 os/arch）忽略条目的 variant：
// skopeo/crane 等工具写出的 arm64 条目通常是 linux/arm64/v8，不能因此判成缺失。
// 任一侧为空（旧 layout 未记录 platform）时按匹配处理，与 SelectForPlatform
// "无 platform 的条目保留"的策略一致。
func PlatformMatches(have, want string) bool {
	if have == "" || want == "" {
		return true
	}
	hp := strings.Split(have, "/")
	wp := strings.Split(want, "/")
	if len(hp) < 2 || len(wp) < 2 {
		return have == want
	}
	if hp[0] != wp[0] || hp[1] != wp[1] {
		return false
	}
	if len(wp) < 3 {
		return true
	}
	return len(hp) >= 3 && hp[2] == wp[2]
}

// LoadImages 把 OCI layout 导入容器运行时。
// 本包与运行时无关：containerd/ctr 的实现由调用方注入。
//
// 签名保持 (dir, refs, dst, importer)：唯一的 Importer 实现会导入整个 layout、
// 忽略 refs，但 refs 仍然有意义——它是调用方声明的"期望 layout 里有哪些镜像"。
// 这里先用 References 做前置校验：refs 里有任何引用不在 index 中就直接报错并列出，
// 而不是导入一份缺镜像的 layout 后在运行时才暴露。dst 只用于错误信息。
func LoadImages(ctx context.Context, dir string, refs []string, dst string, importer Importer) error {
	if importer == nil {
		return fmt.Errorf("ocilayout: missing Importer")
	}
	if _, err := os.Stat(filepath.Join(dir, LayoutFile)); err != nil {
		return fmt.Errorf("ocilayout: %s is not an OCI layout: %w", dir, err)
	}
	present, err := References(dir)
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		refs = present
	} else if missing := missingReferences(present, refs); len(missing) > 0 {
		return fmt.Errorf("ocilayout: OCI layout %s is missing %d declared images: %s", dir, len(missing), strings.Join(missing, ", "))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := importer.Import(ctx, dir, refs); err != nil {
		return fmt.Errorf("ocilayout: failed to import images into %s: %w", dst, err)
	}
	return nil
}

// missingReferences 返回 wanted 中不在 present 里的引用（保持 wanted 顺序，去重）。
func missingReferences(present, wanted []string) []string {
	have := make(map[string]bool, len(present))
	for _, r := range present {
		have[r] = true
	}
	var missing []string
	seen := make(map[string]bool, len(wanted))
	for _, r := range wanted {
		if seen[r] || have[r] {
			continue
		}
		seen[r] = true
		missing = append(missing, r)
	}
	return missing
}
