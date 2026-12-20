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
