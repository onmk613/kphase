package output

import (
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/onmk613/kphase/internal/util/stringsx"
)

// maxWrappedWidth 防止超宽终端把进度行拉得过长；运维输出不需要占满 300 列。
const maxWrappedWidth = 160

// TerminalWidth 返回 w 作为终端时的显示列数；非终端、无法检测或未连接时返回 0。
// 调用方仅应在结果为 0 时裸写文本，这样重定向/管道/CI 日志不会因折行改变内容。
func TerminalWidth(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok || !isTerminal(f) {
		return 0
	}
	if cols, _, err := term.GetSize(int(f.Fd())); err == nil && cols > 0 {
		return clampWidth(cols)
	}
	if raw := os.Getenv("COLUMNS"); raw != "" {
		if cols, err := strconv.Atoi(raw); err == nil {
			return clampWidth(cols)
		}
	}
	return 0
}

func clampWidth(width int) int {
	if width < 0 {
		return 0
	}
	if width > maxWrappedWidth {
		return maxWrappedWidth
	}
	return width
}

// wrapForMarker 按终端宽度折行，并把续行缩进到消息正文的起始列。
// marker 此时尚未着色，因此其显示宽度就是续行需要的空格数。
func wrapForMarker(msg string, width int, marker string) string {
	if strings.Contains(msg, "\x1b[") {
		// 已带 ANSI 的内容（例如加粗的 phase 标题）不做自动折行，避免切坏转义序列。
		return msg
	}
	hasMarker := strings.TrimSpace(marker) != ""
	indent := ""
	avail := width
	if hasMarker {
		markerWidth := stringsx.DisplayWidth(marker) + 1
		indent = strings.Repeat(" ", markerWidth)
		avail -= markerWidth
	}
	if avail < 20 {
		return msg
	}
	var b strings.Builder
	first := true
	for _, line := range strings.Split(msg, "\n") {
		for _, chunk := range strings.Split(stringsx.Wrap(line, avail), "\n") {
			if !first {
				b.WriteString("\n")
				if hasMarker && chunk != "" {
					b.WriteString(indent)
				}
			}
			b.WriteString(chunk)
			first = false
		}
	}
	return b.String()
}
