package stringsx

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// DisplayWidth 返回 s 在终端中的显示列宽。
// 组合字符按 0 列、CJK/全角字符与 emoji 按 2 列计算，保证折行后不会
// 因为把中文当单字节而超出终端边界。
// ANSI CSI 转义序列（颜色、光标控制）不占列宽，例如着色的 "[ok]" 标记
// 在计算续行缩进时必须与未着色时宽度一致。
func DisplayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			if end := ansiCSISequenceEnd(s, i+2); end > 0 {
				i = end
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += runeWidth(r)
		i += size
	}
	return w
}

// ansiCSISequenceEnd 从参数部分起点扫描 CSI 序列，返回终止字节之后的下标。
// CSI 的参数/中间字节在 0x20–0x3f，终止字节在 0x40–0x7e；不完整时返回 0。
func ansiCSISequenceEnd(s string, i int) int {
	for i < len(s) {
		c := s[i]
		i++
		if c >= 0x40 && c <= 0x7e {
			return i
		}
	}
	return 0
}

var wideRanges = [][2]rune{
	{0x1100, 0x115f},
	{0x2329, 0x232a},
	{0x2e80, 0xa4cf},
	{0xac00, 0xd7a3},
	{0xf900, 0xfaff},
	{0xfe10, 0xfe19},
	{0xfe30, 0xfe6f},
	{0xff00, 0xff60},
	{0xffe0, 0xffe6},
	{0x1f300, 0x1f64f},
	{0x1f900, 0x1f9ff},
	{0x20000, 0x3fffd},
}

func runeWidth(r rune) int {
	if r == 0 || r < 32 || (r >= 0x7f && r < 0xa0) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200d {
		return 0
	}
	for _, rg := range wideRanges {
		if r >= rg[0] && r <= rg[1] {
			return 2
		}
	}
	return 1
}

// Wrap 把文本折到 width 显示列以内，保留原有的换行与行首缩进。
// 优先在空格处断行，反引号包裹的行内代码/命令整体不拆（除非它本身超过
// 行宽），超长单词才硬切；width <= 0 时原样返回。
func Wrap(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = wrapLine(line, width)
	}
	return strings.Join(lines, "\n")
}

func wrapLine(line string, width int) string {
	if line == "" || DisplayWidth(line) <= width {
		return line
	}
	indentLen := len(line) - len(strings.TrimLeftFunc(line, unicode.IsSpace))
	indent := line[:indentLen]
	body := line[indentLen:]
	if body == "" {
		return line
	}
	avail := width - DisplayWidth(indent)
	if avail < 1 {
		avail = 1
	}
	parts := wrapBody(body, avail)
	for i := range parts {
		parts[i] = indent + parts[i]
	}
	return strings.Join(parts, "\n")
}

func wrapBody(s string, width int) []string {
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	var lines []string
	for s != "" {
		if DisplayWidth(s) <= width {
			lines = append(lines, s)
			break
		}
		used, end, breakAt, breakAfter := 0, 0, -1, -1
		inCode := false
		for i, r := range s {
			rw := runeWidth(r)
			if used+rw > width {
				break
			}
			used += rw
			end = i + utf8.RuneLen(r)
			if r == '`' {
				inCode = !inCode
				continue
			}
			// 行内代码里的空格不能作为折行点，否则 `kphase node repair`
			// 这类命令会被拆成两行，无法直接复制。
			if !inCode && unicode.IsSpace(r) {
				breakAt = i
				breakAfter = end
			}
		}
		if end == 0 {
			_, size := utf8.DecodeRuneInString(s)
			end = size
		}
		headEnd, next := end, end
		if breakAt > 0 && breakAt < end {
			headEnd, next = breakAt, breakAfter
		}
		head := strings.TrimRightFunc(s[:headEnd], unicode.IsSpace)
		if head == "" {
			_, size := utf8.DecodeRuneInString(s)
			next = size
			head = strings.TrimRightFunc(s[:size], unicode.IsSpace)
			if head == "" {
				s = strings.TrimLeftFunc(s[size:], unicode.IsSpace)
				continue
			}
		}
		lines = append(lines, head)
		s = strings.TrimLeftFunc(s[next:], unicode.IsSpace)
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}
