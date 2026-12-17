package output

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSetProgressToStderrRoutesHumanMessages(t *testing.T) {
	var out, errb bytes.Buffer
	c := NewConsole()
	c.Out, c.Err = &out, &errb
	c.SetProgressToStderr(true)
	c.Infof("进度")
	c.Result(true, "完成")
	if out.Len() != 0 {
		t.Fatalf("stdout must stay clean: %q", out.String())
	}
	if !strings.Contains(errb.String(), "进度") || !strings.Contains(errb.String(), "完成") {
		t.Fatalf("progress must go to stderr: %q", errb.String())
	}
	c.SetProgressToStderr(false)
	c.Infof("回到 stdout")
	if !strings.Contains(out.String(), "回到 stdout") {
		t.Fatalf("progress must return to stdout: %q", out.String())
	}
}

func TestProgressfIsSilentOffTerminalAndClearedByNextWrite(t *testing.T) {
	var out bytes.Buffer
	c := NewConsole()
	c.Out = &out
	c.Progressf("progress %d", 1)
	if out.Len() != 0 {
		t.Fatalf("非终端不应输出带控制字符的进度：%q", out.String())
	}
	// 模拟终端上已有进度行：下一条普通消息必须先清除该行。
	c.progressOpen = true
	c.Infof("完成")
	got := out.String()
	if !strings.HasPrefix(got, "\r\x1b[2K") || !strings.Contains(got, "完成\n") {
		t.Fatalf("普通消息前没有清除进度行：%q", got)
	}
	if c.progressOpen {
		t.Fatal("清除后 progressOpen 应为 false")
	}
}

func TestPhaseStepHighlightsStartAndCompletion(t *testing.T) {
	var out, errb bytes.Buffer
	c := NewConsole()
	c.Out = &out
	c.Err = &errb
	c.Color = true
	finish := c.PhaseStep(8, 14, "control-plane")
	if !strings.Contains(out.String(), "\x1b[1;32m[info]\x1b[0m") ||
		!strings.Contains(out.String(), "phase control-plane (8/14)") {
		t.Fatalf("phase 开始行应带绿色 [info] 与序号：%q", out.String())
	}
	finish(nil)
	if !strings.Contains(out.String(), "\x1b[32m✓\x1b[0m") || !strings.Contains(out.String(), "完成") {
		t.Fatalf("phase 成功结束行应带绿色 ✓ 与耗时：%q", out.String())
	}
	if errb.Len() != 0 {
		t.Fatalf("成功时不应写错误流：%q", errb.String())
	}

	out.Reset()
	errb.Reset()
	finish = c.PhaseStep(9, 14, "host-init")
	finish(errors.New("boom"))
	if !strings.Contains(errb.String(), "✗") || !strings.Contains(errb.String(), "boom") {
		t.Fatalf("phase 失败应写错误流：%q", errb.String())
	}
	if strings.Contains(out.String(), "完成") {
		t.Fatalf("失败时不应打印完成行：%q", out.String())
	}
}
