// Package material 计算物料身份：决定一次打包/加载的是哪一份物料。
//
// kphase 的 release（v1.37.4-kp.1.2）是发行版本号，其中 kp.<N> 标识物料线，
// 最后一位是同一物料线上的修订（不改变物料内容）。物料身份（material key）
// 与完整 release 分开：
//
//   - 官方默认物料：生效 BOM 与内嵌默认 BOM 完全一致（指纹相同）时，
//     物料 key 是该默认 BOM 的物料线，例如 v1.37.4-kp.1。同一物料线上的
//     所有修订（kp.1.0、kp.1.1、...）共用这一份物料。
//   - 站点物料：生效 BOM 与默认不同（cluster.yaml 覆盖了任意组件版本、
//     镜像，kubernetesVersion，或使用 --bom）时，物料 key 是
//     v<生效的 kubernetes>-x-<指纹的前 12 位十六进制>。它不携带 kp.N，
//     因为 kp.N 只是官方物料线的编号，站点自定义组合没有对应的官方线。
//     站点物料是内容寻址的：任何版本的 kphase 只要算出同一个 key 就能复用，
//     与打包它的 kphase 版本无关。
//
// 指纹按固定顺序拼接生效 BOM 中决定物料内容的字段：
//
//	specVersion（打包规则版本，规则变化时递增）
//	os、arch
//	kubernetes
//	按名字排序的组件：name、category、规范化后的 version、source 模板、binaries
//	按引用排序的镜像
//
// 不包含 release（kp 号、修订号）、meta.created、builder。
package material

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/bom"
)

// SpecVersion 是物料指纹算法与打包规则（归档布局、CNI 白名单含义等）的版本。
// 改动打包规则或指纹字段时必须递增，使所有物料 key 整体变化。
const SpecVersion = "1"

// siteSuffixLen 是站点物料 key 中指纹的十六进制长度（48 bit 截断）。
const siteSuffixLen = 12

var siteKeyRe = regexp.MustCompile(`^v[0-9A-Za-z.+-]+-x-[0-9a-f]{12}$`)

// Fingerprint 返回生效 BOM 在指定平台上的物料指纹（完整 sha256 十六进制）。
// b 必须是已经合并 cluster.yaml 覆盖后的生效 BOM。
func Fingerprint(b *bom.BOM, osName, arch string) (string, error) {
	if b == nil {
		return "", errors.New("material: BOM is nil")
	}
	if osName == "" || arch == "" {
		return "", errors.New("material: os and arch are required")
	}
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			// 长度前缀避免字段拼接产生歧义（"ab"+"c" vs "a"+"bc"）。
			_, _ = fmt.Fprintf(h, "%d:%s\n", len(p), p)
		}
	}
	write("kp-material-v"+SpecVersion, osName, arch, b.Kubernetes)
	names := make([]string, 0, len(b.Components))
	for name := range b.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := b.Components[name]
		write("component", name, c.Category, c.Version, c.Source, strings.Join(c.Binaries, ","))
	}
	refs := make([]string, 0)
	for _, img := range b.Images() {
		refs = append(refs, img.Reference())
	}
	sort.Strings(refs)
	for _, ref := range refs {
		write("image", ref)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Key 返回生效 BOM 在指定平台上的物料 key。
// 见包文档：默认 BOM 用物料线，任何覆盖都用 v<k8s>-x-<hash>。
func Key(b *bom.BOM, osName, arch string) (string, error) {
	if b == nil {
		return "", errors.New("material: BOM is nil")
	}
	if osName == "" || arch == "" {
		return "", errors.New("material: os and arch are required")
	}
	fp, err := Fingerprint(b, osName, arch)
	if err != nil {
		return "", err
	}
	def, err := bom.Load()
	if err != nil {
		return "", fmt.Errorf("material: failed to read built-in BOM: %w", err)
	}
	defFp, err := Fingerprint(def, osName, arch)
	if err != nil {
		return "", err
	}
	if fp == defFp {
		rel, err := bom.ParseRelease(b.Release)
		if err != nil {
			return "", fmt.Errorf("material: invalid release %q: %w", b.Release, err)
		}
		return rel.MaterialLine(), nil
	}
	return SiteKey(b.Kubernetes, fp), nil
}

// SiteKey 用生效的 kubernetes 版本与指纹拼出站点物料 key。
func SiteKey(kubernetes, fingerprint string) string {
	if len(fingerprint) > siteSuffixLen {
		fingerprint = fingerprint[:siteSuffixLen]
	}
	return kubernetes + "-x-" + fingerprint
}

// KeyForNode 返回本机平台上的物料 key。
func KeyForNode(b *bom.BOM) (string, error) {
	return Key(b, runtime.GOOS, runtime.GOARCH)
}

// ValidateKey 校验物料 key：只允许官方物料线或站点物料两种形式，
// 并且不允许任何路径分隔符/空白（key 会成为物料目录名）。
func ValidateKey(key string) error {
	if key == "" {
		return errors.New("material: key is empty")
	}
	if strings.ContainsAny(key, "/\\ \t\n") {
		return fmt.Errorf("material: key %q contains an invalid character", key)
	}
	if siteKeyRe.MatchString(key) {
		return nil
	}
	// 官方物料线：v<k8s>-kp.<N>（ParseRelease 也会接受带修订号的完整 release，
	// 但物料 key 不应带修订位——那会让 kp.N.* 无法共享同一份物料）。
	rel, err := bom.ParseRelease(key)
	if err != nil {
		return fmt.Errorf("material: invalid material key %q: %w", key, err)
	}
	if rel.Patch == 0 || rel.Revision != 0 || rel.MaterialLine() != key {
		return fmt.Errorf("material: invalid material key %q: expected v<k8s>-kp.<n> or v<k8s>-x-<12 hex>", key)
	}
	return nil
}
