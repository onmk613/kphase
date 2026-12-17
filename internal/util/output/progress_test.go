package output

import (
	"bytes"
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
