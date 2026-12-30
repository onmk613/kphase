package output

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

// Reporter 接收面向人的进度消息。
type Reporter interface {
	Debugf(format string, args ...any)
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
	Errorf(format string, args ...any)
	// Step 启动一个具名步骤；返回的函数用于结束它。
	Step(name string) func(err error)
	// Result 报告一次检查类操作的结果。
	Result(ok bool, format string, args ...any)
}

// Console 向 stdout/stderr 写消息，可选着色。
type Console struct {
	mu       sync.Mutex
	Out      io.Writer
	Err      io.Writer
	MinLevel Level
	Color    bool
	// Width 覆盖自动检测的终端宽度（0 表示按目标流检测；非终端流不折行）。
	// 便于测试固定折行宽度，也便于嵌入方复用同一套排版。
	Width     int
	prefixLen int
	// progressToStderr 把 Infof/Step/Result 改写到 Err（--output json|yaml）。
	progressToStderr bool
	// progressOpen 表示当前终端行上有尚未清掉的原地进度（\r 覆盖）。
	progressOpen bool
}

// NewConsole 返回使用进程标准流的控制台 reporter。
func NewConsole() *Console {
	return &Console{
		Out:      os.Stdout,
		Err:      os.Stderr,
		MinLevel: LevelInfo,
		Color:    isTerminal(os.Stdout),
	}
}

// SetVerbose 启用调试消息。
func (c *Console) SetVerbose(v bool) {
	if v {
		c.MinLevel = LevelDebug
	}
}

// SetProgressToStderr 把面向人的进度消息从 stdout 改到 stderr。
// `--output json|yaml` 时 stdout 只应留下机器可读的正文；进度日志混进去会让
// `kphase ... -o json | jq` 直接失败。
func (c *Console) SetProgressToStderr(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.progressToStderr = on
}

// progressWriter 返回面向人的进度消息应写入的流。
func (c *Console) progressWriter() io.Writer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.progressWriterLocked()
}

func (c *Console) progressWriterLocked() io.Writer {
	if c.progressToStderr && c.Err != nil {
		return c.Err
	}
	return c.Out
}

// Progressf 在当前终端行上原地刷新进度（\r 回车覆盖），用于长下载。
// 目标不是终端（管道、日志、测试 buffer）时静默，避免把日志刷爆；
// 下一个普通消息会先清掉这一行再输出。它不进入 Reporter 接口，避免
// 要求测试里的所有 reporter 实现都新增方法。
func (c *Console) Progressf(format string, args ...any) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.progressWriterLocked()
	if f, ok := w.(*os.File); !ok || !isTerminal(f) {
		return
	}
	_, _ = fmt.Fprintf(w, "\r\x1b[2K%s", fmt.Sprintf(format, args...))
	c.progressOpen = true
}

// ProgressRedirected 报告进度是否已改写到 stderr。
// 调用方据此把其它面向人的正文（例如安装计划）也写到 stderr，保证 stdout 干净。
func (c *Console) ProgressRedirected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.progressToStderr && c.Err != nil
}

// Discard 返回丢弃所有消息的 reporter
func Discard() Reporter { return discardReporter{} }

type discardReporter struct{}

func (discardReporter) Debugf(string, ...any)       {}
func (discardReporter) Infof(string, ...any)        {}
func (discardReporter) Warnf(string, ...any)        {}
func (discardReporter) Errorf(string, ...any)       {}
func (discardReporter) Step(string) func(error)     { return func(error) {} }
func (discardReporter) Result(bool, string, ...any) {}

func (c *Console) write(w io.Writer, level Level, marker, format string, args ...any) {
	if level < c.MinLevel {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.progressOpen {
		if target := c.progressWriterLocked(); target != nil {
			_, _ = io.WriteString(target, "\r\x1b[2K")
		}
		c.progressOpen = false
	}
	msg := fmt.Sprintf(format, args...)
	if width := c.messageWidthLocked(w); width > 0 {
		msg = wrapForMarker(msg, width, marker)
	}
	if c.Color {
		marker = colour(level, marker)
	}
	if strings.TrimSpace(marker) == "" {
		_, _ = fmt.Fprintln(w, msg)
		return
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", marker, msg)
}

// messageWidthLocked 返回当前目标流的可用宽度。调用方必须持有 c.mu。
func (c *Console) messageWidthLocked(w io.Writer) int {
	if c.Width > 0 {
		return clampWidth(c.Width)
	}
	return TerminalWidth(w)
}

func (c *Console) Debugf(format string, args ...any) {
	c.write(c.progressWriter(), LevelDebug, c.markerAtDepth("·"), format, args...)
}

func (c *Console) Infof(format string, args ...any) {
	c.write(c.progressWriter(), LevelInfo, c.markerAtDepth("→"), format, args...)
}

func (c *Console) Warnf(format string, args ...any) {
	c.write(c.Err, LevelWarn, c.markerAtDepth("warning:"), format, args...)
}

func (c *Console) Errorf(format string, args ...any) {
	c.write(c.Err, LevelError, c.markerAtDepth("error:"), format, args...)
}

// markerAtDepth 给普通消息加当前步骤缩进，使 phase/Step 内的进度、告警和
// 结果在视觉上归属该步骤。Step/PhaseStep 自己构造 marker 缩进，不走这里，
// 避免双重缩进。
func (c *Console) markerAtDepth(marker string) string {
	if c == nil || strings.TrimSpace(marker) == "" {
		return marker
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.prefixLen <= 0 {
		return marker
	}
	return strings.Repeat("  ", c.prefixLen) + marker
}

// Step 报告一个具名步骤的开始与结束。
func (c *Console) Step(name string) func(err error) {
	c.mu.Lock()
	c.prefixLen++
	indent := strings.Repeat("  ", c.prefixLen-1)
	c.mu.Unlock()
	c.write(c.progressWriter(), LevelInfo, indent+"→", "%s", name)
	return func(err error) {
		c.mu.Lock()
		c.prefixLen--
		c.mu.Unlock()
		if err != nil {
			// 错误详情统一由 main 的最终 error 行打印，这里只标记步骤失败，
			// 避免同一条根因在终端里出现两次。
			c.write(c.Err, LevelWarn, indent+"  ✗", "%s failed", name)
			return
		}
		c.write(c.progressWriter(), LevelDebug, indent+"  ✓", "%s", name)
	}
}

// PhaseStep 开始一个顶层 phase 的醒目标题，并返回结束函数。
// 与 Step 的区别：开始行带顺序编号，成功结束行在 Info 级别
// 显示（Step 的成功结束只在 --verbose 下显示）。测试/嵌入的自定义 Reporter
// 不实现本方法时，Runner 会退回 Step。
func (c *Console) PhaseStep(index, total int, name string) func(error) {
	if c == nil {
		return func(error) {}
	}
	c.mu.Lock()
	c.prefixLen++
	c.mu.Unlock()
	title := fmt.Sprintf("phase %s (%d/%d)", name, index, total)
	if c.Color {
		title = "\x1b[1m" + title + "\x1b[0m"
	}
	c.write(c.progressWriter(), LevelInfo, "→", "%s", title)
	started := time.Now()
	return func(err error) {
		c.mu.Lock()
		c.prefixLen--
		c.mu.Unlock()
		elapsed := time.Since(started).Round(100 * time.Millisecond)
		if err != nil {
			c.write(c.Err, LevelWarn, "  ✗", "%s failed after %s", title, elapsed)
			return
		}
		marker := "  ✓"
		if c.Color {
			marker = "  \x1b[32m✓\x1b[0m"
		}
		c.write(c.progressWriter(), LevelInfo, marker, "%s completed in %s", title, elapsed)
	}
}

// Result 报告一次检查结果。
func (c *Console) Result(ok bool, format string, args ...any) {
	marker := "[ok]"
	if !ok {
		marker = "[fail]"
	}
	if c.Color {
		if ok {
			marker = "\x1b[32m[ok]\x1b[0m"
		} else {
			marker = "\x1b[31m[fail]\x1b[0m"
		}
	}
	c.write(c.progressWriter(), LevelInfo, c.markerAtDepth(marker), format, args...)
}

// colour 用与级别匹配的 ANSI 颜色包裹 marker。
func colour(level Level, marker string) string {
	switch level {
	case LevelWarn:
		return "\x1b[33m" + marker + "\x1b[0m"
	case LevelError:
		return "\x1b[31m" + marker + "\x1b[0m"
	default:
		return marker
	}
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
