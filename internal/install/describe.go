package install

import (
	"fmt"
	"strings"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

const defaultPlanWidth = 100

// Describe 渲染计划，用于 `kphase init/join/node repair` 的计划输出。
// 默认宽度适合普通终端；CLI 可用 DescribeAt 跟随实际终端列数。
func (p Plan) Describe() string {
	return p.DescribeAt(defaultPlanWidth)
}

// DescribeAt 按给定显示宽度渲染计划：标题一行为摘要，phase 顺序与说明
// 各自折行并对齐到正文起始列，避免一条超长行并排挤满整个终端。
func (p Plan) DescribeAt(width int) string {
	if width < 40 {
		width = 40
	}
	var b strings.Builder
	action := string(p.Action)
	if p.Action == ActionSync {
		action = "repair"
	}
	title := fmt.Sprintf("Plan: %s on %s (%s)", action, p.NodeName, p.Address)
	if p.ConfigName != "" && p.ConfigName != p.NodeName {
		title += fmt.Sprintf(", config identity %s", p.ConfigName)
	}
	roles := (clusterconfig.Host{Roles: p.Roles}).RolesString()
	if roles == "" {
		roles = "unknown"
	}
	title += fmt.Sprintf(", roles %s", roles)
	b.WriteString(stringsx.Wrap(title, width))
	b.WriteString("\n")

	phaseOrder := strings.Join(p.Phases, " → ")
	if phaseOrder == "" {
		phaseOrder = "none"
	}
	writeWrapped(&b, "  Phase order: ", phaseOrder, width)
	if len(p.Reasons) > 0 {
		b.WriteString("  Reasons:\n")
		for _, reason := range p.Reasons {
			writeWrapped(&b, "    - ", reason, width)
		}
	}
	if len(p.Warnings) > 0 {
		b.WriteString("  Warnings:\n")
		for _, warning := range p.Warnings {
			writeWrapped(&b, "    - ", warning, width)
		}
	}
	return b.String()
}

// writeWrapped 写一行带前缀的文本；折出的续行与正文首列对齐，而不是回到行首。
func writeWrapped(b *strings.Builder, prefix, text string, width int) {
	avail := width - stringsx.DisplayWidth(prefix)
	if avail < 20 {
		avail = 20
	}
	lines := strings.Split(stringsx.Wrap(text, avail), "\n")
	indent := strings.Repeat(" ", stringsx.DisplayWidth(prefix))
	for i, line := range lines {
		if i == 0 {
			b.WriteString(prefix)
		} else {
			b.WriteString(indent)
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
}
