package stringsx

import (
	"strings"
	"testing"
)

func TestWrapBreaksLongLinesAtWordBoundaries(t *testing.T) {
	in := "the quick brown fox jumps over the lazy dog and keeps running past the edge"
	got := Wrap(in, 24)
	lines := strings.Split(got, "\n")
	if len(lines) < 2 {
		t.Fatalf("长行应被折行: %q", got)
	}
	for i, line := range lines {
		if w := DisplayWidth(line); w > 24 {
			t.Fatalf("第 %d 行宽度 %d > 24: %q", i+1, w, line)
		}
	}
	if joined := strings.Join(strings.Fields(got), " "); joined != in {
		t.Fatalf("折行不应丢词: got %q want %q", joined, in)
	}
}

func TestWrapPreservesExplicitNewlinesAndIndentation(t *testing.T) {
	got := Wrap("  alpha beta gamma\n\ndelta", 12)
	lines := strings.Split(got, "\n")
	if len(lines) < 3 {
		t.Fatalf("应保留显式换行: %q", got)
	}
	if !strings.Contains(got, "\n\n") {
		t.Fatalf("空行应保留为空: %q", got)
	}
	for i, line := range lines {
		if line != "" && DisplayWidth(line) > 12 {
			t.Fatalf("第 %d 行宽度 %d > 12: %q", i+1, DisplayWidth(line), line)
		}
		if i < 2 && !strings.HasPrefix(line, "  ") {
			t.Fatalf("缩进行折行后应保留行首缩进: %q", got)
		}
	}
	if !strings.Contains(got, "alpha") || !strings.Contains(got, "delta") {
		t.Fatalf("折行内容丢失: %q", got)
	}
}

func TestWrapHardBreaksUnbreakableTokens(t *testing.T) {
	got := Wrap("abcdefghij", 4)
	if got != "abcd\nefgh\nij" {
		t.Fatalf("超长单词应硬切: %q", got)
	}
}

func TestWrapKeepsInlineCodeIntact(t *testing.T) {
	in := "Run `kphase node repair` on a master now"
	got := Wrap(in, 24)
	if !strings.Contains(got, "`kphase node repair`") {
		t.Fatalf("行内命令不应被拆开: %q", got)
	}
	for i, line := range strings.Split(got, "\n") {
		if w := DisplayWidth(line); w > 24 {
			t.Fatalf("第 %d 行宽度 %d > 24: %q", i+1, w, line)
		}
	}
	if joined := strings.Join(strings.Fields(got), " "); joined != in {
		t.Fatalf("折行不应丢词: got %q want %q", joined, in)
	}
}

func TestWrapHardBreaksOversizedInlineCode(t *testing.T) {
	code := "`" + strings.Repeat("x", 20) + "`"
	in := "run " + code + " now"
	got := Wrap(in, 10)
	for i, line := range strings.Split(got, "\n") {
		if w := DisplayWidth(line); w > 10 {
			t.Fatalf("第 %d 行宽度 %d > 10: %q", i+1, w, line)
		}
	}
	strip := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if strip(got) != strip(in) {
		t.Fatalf("硬切不应丢内容: got %q want %q", got, in)
	}
}

func TestWrapCountsCJKDisplayWidth(t *testing.T) {
	got := Wrap("你好世界测试", 4)
	for _, line := range strings.Split(got, "\n") {
		if w := DisplayWidth(line); w > 4 {
			t.Fatalf("CJK 行宽 %d > 4: %q", w, line)
		}
	}
	if !strings.Contains(got, "你") || !strings.Contains(got, "试") {
		t.Fatalf("CJK 内容丢失: %q", got)
	}
}

func TestDisplayWidthIgnoresANSI(t *testing.T) {
	plain := "[ok] host baseline applied"
	colored := "\x1b[32m[ok]\x1b[0m host baseline applied"
	if got, want := DisplayWidth(colored), DisplayWidth(plain); got != want {
		t.Fatalf("ANSI 转义不应占列宽: got %d want %d", got, want)
	}
	if got := DisplayWidth("\x1b[1mphase\x1b[0m"); got != 5 {
		t.Fatalf("加粗标题宽度应为 5，实际 %d", got)
	}
	// 不完整的转义序列按普通字符处理，不能吞掉后面的正文。
	if got := DisplayWidth("\x1b[32"); got != 3 {
		t.Fatalf("不完整转义序列应按普通字符计宽（ESC=0），实际 %d", got)
	}
}
