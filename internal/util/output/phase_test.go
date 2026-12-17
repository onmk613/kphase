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
