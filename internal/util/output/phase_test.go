package output

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestPhaseStepHighlightsStartAndCompletion(t *testing.T) {
	var out, errb bytes.Buffer
	c := NewConsole()
	c.Out = &out
	c.Err = &errb
	c.Color = true
	finish := c.PhaseStep(8, 14, "control-plane")
	if !strings.Contains(out.String(), "\x1b[1mphase control-plane (8/14)\x1b[0m") ||
		!strings.Contains(out.String(), "phase control-plane (8/14)") {
		t.Fatalf("phase 开始行应带加粗标题与序号：%q", out.String())
	}
	finish(nil)
	if !strings.Contains(out.String(), "\x1b[32m✓\x1b[0m") || !strings.Contains(out.String(), "completed in") {
		t.Fatalf("phase 成功结束行应带绿色 ✓ 与耗时：%q", out.String())
	}
	if errb.Len() != 0 {
		t.Fatalf("成功时不应写错误流：%q", errb.String())
	}

	out.Reset()
	errb.Reset()
	finish = c.PhaseStep(9, 14, "host-init")
	finish(errors.New("boom"))
	if !strings.Contains(errb.String(), "✗") || !strings.Contains(errb.String(), "failed after") {
		t.Fatalf("phase 失败应写错误流：%q", errb.String())
	}
	if strings.Contains(out.String(), "completed") {
		t.Fatalf("失败时不应打印完成行：%q", out.String())
	}
	if strings.Contains(errb.String(), "boom") {
		t.Fatalf("phase 失败行不应重复打印根因（由 main 的最终 error 行负责）：%q", errb.String())
	}
}

func TestConsoleIndentsMessagesInsidePhase(t *testing.T) {
	var out, errOut bytes.Buffer
	c := &Console{Out: &out, Err: &errOut, MinLevel: LevelInfo}
	finish := c.PhaseStep(2, 5, "host-init")
	c.Infof("wrote /etc/sysctl.d/90-kphase.conf")
	c.Warnf("host baseline needs a reload")
	c.Result(true, "host baseline applied")
	finish(nil)
	c.Infof("top-level message")

	for _, want := range []string{
		"  → wrote /etc/sysctl.d/90-kphase.conf",
		"  [ok] host baseline applied",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("phase 内消息缺少缩进 %q:\n%s", want, out.String())
		}
	}
	if !strings.Contains(errOut.String(), "  warning: host baseline needs a reload") {
		t.Fatalf("phase 内告警应继承缩进:\n%s", errOut.String())
	}
	if !strings.Contains(out.String(), "\n→ top-level message\n") {
		t.Fatalf("phase 结束后的消息不应继续缩进:\n%s", out.String())
	}
}

func TestColoredResultUsesSameHangingIndentAsPlain(t *testing.T) {
	msg := strings.Repeat("word ", 40)
	render := func(color bool) string {
		var out bytes.Buffer
		c := &Console{Out: &out, Err: &out, MinLevel: LevelInfo, Width: 40, Color: color}
		c.Result(true, "%s", msg)
		return out.String()
	}
	plain, colored := render(false), render(true)
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	coloredLines := strings.Split(strings.TrimRight(colored, "\n"), "\n")
	if len(plainLines) < 2 || len(plainLines) != len(coloredLines) {
		t.Fatalf("着色前后折行行数应一致: plain=%d colored=%d\n%q\n%q", len(plainLines), len(coloredLines), plain, colored)
	}
	plainIndent := len(plainLines[1]) - len(strings.TrimLeft(plainLines[1], " "))
	coloredIndent := len(coloredLines[1]) - len(strings.TrimLeft(coloredLines[1], " "))
	if plainIndent != coloredIndent {
		t.Fatalf("着色后续行缩进应一致: plain=%d colored=%d\n%q\n%q", plainIndent, coloredIndent, plain, colored)
	}
}
