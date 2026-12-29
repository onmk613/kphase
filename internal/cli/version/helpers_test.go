package version_test

import (
	"strings"
	"testing"
)

type textComponent struct {
	name    string
	version string
}

// textComponents 解析 "Pinned component versions:" 之后的组件行。
func textComponents(t *testing.T, out string) []textComponent {
	t.Helper()
	lines := strings.Split(out, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "Pinned component versions:" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("输出缺少组件版本标题:\n%s", out)
	}
	var components []textComponent
	for _, line := range lines[start:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("无法解析组件行 %q:\n%s", line, out)
		}
		components = append(components, textComponent{name: fields[0], version: fields[1]})
	}
	if len(components) == 0 {
		t.Fatalf("没有解析到组件:\n%s", out)
	}
	return components
}
