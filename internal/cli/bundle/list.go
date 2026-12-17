package bundle

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/pack"
)

const (
	// rowKindBinary / rowKindImage 是统一列表里的两种行。
	rowKindBinary = "binary"
	rowKindImage  = "image"
)

// listRow 是 `kphase bundle list` 的一行：一个二进制或一个镜像。
// Kind 区分两者，Target 对二进制是物料内路径，对镜像是完整引用（tag）。
type listRow struct {
	Kind      string `json:"kind"`
	Component string `json:"component"`
	Category  string `json:"category,omitempty"`
	Version   string `json:"version,omitempty"`
	Target    string `json:"target"`
	Status    string `json:"status"`
	Size      int64  `json:"size,omitzero"`
}

// listView 是 `list` 的机器可读输出。二进制与镜像共用 Items，用 kind 区分。
type listView struct {
	Release    string    `json:"release"`
	Kubernetes string    `json:"kubernetes,omitempty"`
	OS         string    `json:"os"`
	Arch       string    `json:"arch"`
	Dir        string    `json:"dir,omitempty"`
	Installed  bool      `json:"installed"`
	Items      []listRow `json:"items"`
}

// newListCmd 是 `kphase bundle list`。
func newListCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		category string
		arch     string
		bomPath  string
	)
	cmd := &cobra.Command{
		Use:   "list [<archive>]",
		Short: "列出物料计划或归档内容（二进制 + 镜像）",
		Long: `无参数时按 BOM/cluster.yaml 列出组件二进制与镜像，并标记本地物料库是否已具备；
带归档参数时只读 meta.json，不解包、不写文件。

二进制行显示物料内路径，镜像行显示完整引用（tag）；两者用 kind 区分，
不再需要 --images。一个归档只包含一个架构，平台由顶层“平台”字段说明，不再逐行重复。
--category 按组件类别过滤（镜像跟随其组件类别）。
计划模式和 pack 使用同一套来源：-f cluster.yaml 控制版本覆盖，
--bom 替换组件列表与获取 URL。
默认目标 linux/amd64（与 pack 一致）；一次只列一个架构。`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if category != "" && !bom.CategoryValid(category) {
				return fmt.Errorf("未知类别 %q：可用 %s", category, strings.Join(bom.CategoryNames(), ", "))
			}
			if len(args) == 1 {
				for _, name := range []string{"arch", "bom"} {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("归档模式不支持 --%s（只读 meta.json；计划模式才需要它）", name)
					}
				}
				if cmd.Flags().Changed("config") {
					return fmt.Errorf("归档模式不支持 -f/--config（只读 meta.json）")
				}
				return runListArchive(cmd, opts, args[0], category)
			}
			return runListPlan(cmd, opts, category, arch, bomPath)
		},
	}
	cmd.Flags().StringVar(&category, "category", "", "只列出某个类别（k8s/etcd/runtime/cni/network/addon/lb/image）")
	cmd.Flags().StringVar(&arch, "arch", "", "目标架构（默认 linux/amd64，与 pack 一致；一次一个）")
	cmd.Flags().StringVar(&bomPath, "bom", "", "覆盖内置 BOM（自定义发行版/测试）")
	return options.Add(cmd, opts, options.ConfigFlag|options.OutputFlag|options.DataDirFlag)
}

func runListArchive(cmd *cobra.Command, opts *options.GlobalOptions, archivePath, category string) error {
	meta, err := artifact.ReadMetaFromArchive(archivePath)
	if err != nil {
		return err
	}
	view := &listView{
		Release:    meta.Release,
		Kubernetes: meta.Kubernetes,
		OS:         meta.OS,
		Arch:       meta.Arch,
		Dir:        archivePath,
		Installed:  true,
	}

	components := make(map[string]artifact.ComponentEntry, len(meta.Components))
	for _, c := range meta.Components {
		components[c.Name] = c
	}
	files := make(map[string][]artifact.FileEntry, len(meta.Components))
	for _, f := range meta.Files {
		if f.Component == "" {
			continue
		}
		files[f.Component] = append(files[f.Component], f)
	}
	for _, c := range meta.Components {
		if category != "" && c.Category != category {
			continue
		}
		for _, f := range files[c.Name] {
			view.Items = append(view.Items, listRow{
				Kind:      rowKindBinary,
				Component: c.Name,
				Category:  c.Category,
				Version:   c.Version,
				Target:    f.Path,
				Status:    "ok",
				Size:      f.Size,
			})
		}
	}

	for _, img := range meta.Images {
		c := components[img.Component]
		categoryName := c.Category
		if categoryName == "" {
			categoryName = bom.CategoryImage
		}
		if category != "" && categoryName != category {
			continue
		}
		view.Items = append(view.Items, listRow{
			Kind:      rowKindImage,
			Component: img.Component,
			Category:  categoryName,
			Version:   c.Version,
			Target:    img.Reference,
			Status:    "ok",
		})
	}
	sortListRows(view.Items)
	return printListView(cmd.OutOrStdout(), opts.Output, view)
}

func runListPlan(cmd *cobra.Command, opts *options.GlobalOptions, category, archFlag, bomPath string) error {
	cfgPath, cfgExists := opts.ClusterConfigPath()
	if !cfgExists {
		cfgPath = ""
	}
	b, err := pack.EffectiveBOM(bomPath, cfgPath, func(w string) {
		opts.ReporterOrDiscard().Warnf("%s", w)
	})
	if err != nil {
		return err
	}
	if !cfgExists {
		opts.ReporterOrDiscard().Warnf("未找到 cluster.yaml，按 BOM 的默认版本列出")
	}
	arch, err := resolveArch(b, archFlag)
	if err != nil {
		return err
	}
	rel := b.Release
	dir, err := releaseDir(opts, rel)
	if err != nil {
		return err
	}
	local, err := artifact.LoadMeta(dir)
	if err != nil {
		local = nil
	}
	view := &listView{
		Release:    rel,
		Kubernetes: b.Kubernetes,
		OS:         "linux",
		Arch:       arch,
		Dir:        dir,
		Installed:  local != nil,
	}
	targetPlatform := joinPlatform(view.OS, view.Arch)
	localImages := localImagePlatforms(filepath.Join(dir, artifact.DirImages))

	for _, name := range b.Names() {
		c := b.Components[name]
		if category != "" && c.Category != category {
			continue
		}
		for _, bin := range c.Binaries {
			bundleRel := artifact.BundlePath(c.Category, bin)
			row := listRow{
				Kind:      rowKindBinary,
				Component: name,
				Category:  c.Category,
				Version:   c.Version,
				Target:    bundleRel,
			}
			if entry, ok := local.Find(bundleRel); ok {
				row.Status = "ok"
				row.Size = entry.Size
			} else if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(bundleRel))); err == nil && info.Mode().IsRegular() {
				row.Status = "unlisted"
				row.Size = info.Size()
			} else {
				row.Status = "missing"
			}
			view.Items = append(view.Items, row)
		}
		if c.Image == "" {
			continue
		}
		img, err := b.Image(name)
		if err != nil {
			return err
		}
		view.Items = append(view.Items, listRow{
			Kind:      rowKindImage,
			Component: name,
			Category:  c.Category,
			Version:   c.Version,
			Target:    img.Reference(),
			Status:    imageStatus(localImages[img.Reference()], targetPlatform),
		})
	}
	sortListRows(view.Items)
	return printListView(cmd.OutOrStdout(), opts.Output, view)
}

// localImagePlatforms 读取本地 OCI layout 的引用 → 平台列表。
// layout 不存在/损坏时返回 nil：调用方按“缺失”处理，而不是让 list 失败。
func localImagePlatforms(dir string) map[string][]string {
	entries, err := ocilayout.ReadIndex(dir)
	if err != nil {
		return nil
	}
	out := make(map[string][]string, len(entries))
	for _, e := range entries {
		out[e.Reference] = append(out[e.Reference], e.Platform)
	}
	return out
}

// imageStatus 返回镜像在本地 layout 里的状态。
// 平台匹配规则与 pack 的 missingImageRefs 一致：空平台（旧 layout）按任意平台接受；
// 只有其它平台时判缺失。调用方不再逐行展示平台——一个归档/物料库只有一个目标架构，
// 平台已经在顶层“平台”字段里说明。
func imageStatus(platforms []string, target string) string {
	for _, p := range platforms {
		if p == "" || p == target {
			return "ok"
		}
	}
	return "missing"
}

// joinPlatform 拼接 os/arch；缺一个时只返回存在的部分。
func joinPlatform(osName, arch string) string {
	switch {
	case osName == "":
		return arch
	case arch == "":
		return osName
	default:
		return osName + "/" + arch
	}
}

// sortListRows 按 BOM 类别顺序、组件名、二进制优先于镜像、目标排序，
// 让计划模式与归档模式的输出顺序一致。
func sortListRows(rows []listRow) {
	ranks := make(map[string]int, len(bom.CategoryNames()))
	for i, name := range bom.CategoryNames() {
		ranks[name] = i
	}
	rank := func(category string) int {
		if r, ok := ranks[category]; ok {
			return r
		}
		return len(ranks)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if rank(a.Category) != rank(b.Category) {
			return rank(a.Category) < rank(b.Category)
		}
		if a.Component != b.Component {
			return a.Component < b.Component
		}
		if a.Kind != b.Kind {
			return a.Kind == rowKindBinary
		}
		return a.Target < b.Target
	})
}

func printListView(out io.Writer, output string, view *listView) error {
	return utils.Print(out, output, view, func(w io.Writer) error {
		fields := map[string]string{
			"release":    view.Release,
			"kubernetes": view.Kubernetes,
			"平台":         joinPlatform(view.OS, view.Arch),
			"位置":         view.Dir,
			"可用":         term.YesNo(view.Installed),
		}
		_, _ = fmt.Fprint(w, term.KeyValuesAligned(fields))
		rows := make([][]string, 0, len(view.Items))
		for _, r := range view.Items {
			rows = append(rows, []string{
				dash(r.Component),
				dash(r.Category),
				dash(r.Version),
				dash(r.Target),
				r.Kind,
				statusLabel(r.Status),
			})
		}
		_, _ = fmt.Fprint(w, term.Table([]string{"COMPONENT", "CATEGORY", "VERSION", "TARGET", "KIND", "LOCAL"}, rows))
		return nil
	})
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func statusLabel(s string) string {
	switch s {
	case "ok":
		return "✓"
	case "missing":
		return "缺失"
	case "unlisted":
		return "不在 meta"
	default:
		return "-"
	}
}
