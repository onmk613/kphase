package term

import (
	"fmt"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/util/stringsx"
)

// Table 渲染对齐的表格（左对齐、无边框）。
func Table(headers []string, rows [][]string) string {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = displayWidth(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && displayWidth(cell) > widths[i] {
				widths[i] = displayWidth(cell)
			}
		}
	}
	var b strings.Builder
	writeRow := func(cells []string) {
		for i := range widths {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			if i == len(widths)-1 {
				b.WriteString(cell)
			} else {
				b.WriteString(cell)
				b.WriteString(strings.Repeat(" ", widths[i]-displayWidth(cell)+2))
			}
		}
		b.WriteString("\n")
	}
	writeRow(headers)
	seps := make([]string, len(widths))
	for i := range seps {
		seps[i] = strings.Repeat("-", widths[i])
	}
	writeRow(seps)
	for _, row := range rows {
		writeRow(row)
	}
	return b.String()
}

// displayWidth 返回 s 的终端列宽（与折行共用同一套 wcwidth 近似规则）。
func displayWidth(s string) int {
	return stringsx.DisplayWidth(s)
}

// KeyValues 渲染确定性的 "key: value" 列表。
func KeyValues(pairs map[string]string) string {
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%-28s %s\n", k+":", pairs[k])
	}
	return b.String()
}

// KeyValue 是一个保持调用方顺序的键/值对。
type KeyValue struct {
	Key   string
	Value string
}

// KeyValuesOrdered 按给定顺序渲染对齐的键/值列表。
// 输出是 bundle/version 等命令的既有契约（键宽按整表最大值对齐、值前固定两列）。
func KeyValuesOrdered(pairs []KeyValue) string {
	width := 0
	for _, p := range pairs {
		if len(p.Key) > width {
			width = len(p.Key)
		}
	}
	var b strings.Builder
	for _, p := range pairs {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, p.Key, p.Value)
	}
	return b.String()
}

// KeyValuesAligned 渲染按键名排序的键值列表。
func KeyValuesAligned(pairs map[string]string) string {
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make([]KeyValue, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, KeyValue{Key: k, Value: pairs[k]})
	}
	return KeyValuesOrdered(ordered)
}

// YesNo 把布尔值渲染为 "yes"/"no"，供表格输出复用。
func YesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}
