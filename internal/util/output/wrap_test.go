package output

import (
	"bytes"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/util/stringsx"
)

func TestConsoleWrapsLongProgressWithHangingIndent(t *testing.T) {
	var out bytes.Buffer
	c := &Console{Out: &out, Err: &out, MinLevel: LevelInfo, Width: 40}
	c.Infof("the quick brown fox jumps over the lazy dog and keeps running past the edge")
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("长进度消息应折行: %q", out.String())
	}
	if !strings.HasPrefix(lines[0], "→ the quick") {
		t.Fatalf("首行应保留进度标记: %q", lines[0])
	}
	for i, line := range lines {
		if w := stringsx.DisplayWidth(line); w > 40 {
			t.Fatalf("第 %d 行宽度 %d > 40: %q", i+1, w, line)
		}
		if i > 0 && !strings.HasPrefix(line, "  ") {
			t.Fatalf("续行应缩进到正文起始列: %q", line)
		}
	}
	flat := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(flat, "running past the edge") {
		t.Fatalf("折行后正文丢失: %q", flat)
	}
}

func TestConsoleWrapsMultilineWarningAsOneBlock(t *testing.T) {
	var out, errOut bytes.Buffer
	c := &Console{Out: &out, Err: &errOut, MinLevel: LevelInfo, Width: 52}
	c.Warnf("Master join credential. Only use it for control-plane joins; run kphase token create again for a worker.\n" +
		"- certificateKey was rotated: earlier master join commands no longer work.")
	lines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("多行告警应折成紧凑块: %q", errOut.String())
	}
	if !strings.HasPrefix(lines[0], "warning: ") {
		t.Fatalf("告警块只应在第一行加标记: %q", lines[0])
	}
	for i, line := range lines {
		if w := stringsx.DisplayWidth(line); w > 52 {
			t.Fatalf("第 %d 行宽度 %d > 52: %q", i+1, w, line)
		}
		if i > 0 && !strings.HasPrefix(line, "         ") {
			t.Fatalf("告警续行应与正文对齐: %q", line)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("告警不应写 stdout: %q", out.String())
	}
}

func TestConsoleKeepsInlineCommandsCopyable(t *testing.T) {
	var out, errOut bytes.Buffer
	c := &Console{Out: &out, Err: &errOut, MinLevel: LevelInfo, Width: 160}
	c.Warnf("node is available; the kubelet serving certificate must be approved by a master " +
		"(only affects kubectl logs/exec/port-forward). Run `kphase node repair` on a master " +
		"(it approves backlogged serving CSRs in the cluster), or use `kubectl certificate approve`")
	got := errOut.String()
	for _, command := range []string{"`kphase node repair`", "`kubectl certificate approve`"} {
		if !strings.Contains(got, command) {
			t.Fatalf("告警折行不应拆开命令 %s: %q", command, got)
		}
	}
	for i, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if w := stringsx.DisplayWidth(line); w > 160 {
			t.Fatalf("第 %d 行宽度 %d > 160: %q", i+1, w, line)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("告警不应写 stdout: %q", out.String())
	}
}

func TestConsoleLeavesNonTerminalOutputUnwrappedByDefault(t *testing.T) {
	var out bytes.Buffer
	c := &Console{Out: &out, Err: &out, MinLevel: LevelInfo}
	long := strings.Repeat("abcdefghij", 20)
	c.Infof("%s", long)
	if got := strings.TrimSuffix(out.String(), "\n"); got != "→ "+long {
		t.Fatalf("非终端流不应自动折行: %q", got)
	}
}
