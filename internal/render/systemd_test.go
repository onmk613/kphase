package render

import (
	"strings"
	"testing"
)

// TestSystemdUnitRendersExecStartAsContinuationLines 锁定 unit 的可读性：
// 参数一多时 ExecStart 按 systemd 反斜杠续行展开，一行一个参数；
// 每个 token 都是双引号字面量（见 execStartEscaper）。
func TestSystemdUnitRendersExecStartAsContinuationLines(t *testing.T) {
	unit := SystemdUnit{
		Description: "kphase managed test",
		ExecStart:   "/usr/local/bin/kube-apiserver --a=1 --b=2",
	}
	got := unit.Render()
	want := "ExecStart=\"/usr/local/bin/kube-apiserver\" \\\n" +
		"    \"--a=1\" \\\n" +
		"    \"--b=2\"\n"
	if !strings.Contains(got, want) {
		t.Fatalf("ExecStart 未按续行渲染:\n%s", got)
	}
	if strings.Contains(got, "--b=2 \\") {
		t.Fatalf("最后一个参数不应带续行反斜杠:\n%s", got)
	}
}

// TestSystemdUnitSingleArgExecStartStaysOneLine 确认无参数组件（containerd）
// 不会被改写成带反斜杠的空续行。
func TestSystemdUnitSingleArgExecStartStaysOneLine(t *testing.T) {
	unit := SystemdUnit{ExecStart: "/usr/local/bin/containerd"}
	got := unit.Render()
	if !strings.Contains(got, "ExecStart=\"/usr/local/bin/containerd\"\n") {
		t.Fatalf("单参数 ExecStart 应保持一行:\n%s", got)
	}
	if strings.Contains(got, "ExecStart=\"/usr/local/bin/containerd\" \\") {
		t.Fatalf("单参数 ExecStart 不应有续行:\n%s", got)
	}
}

// TestRenderExecStartEmpty 防御空值：仍输出一条合法的 ExecStart 指令。
func TestRenderExecStartEmpty(t *testing.T) {
	if got := renderExecStart(""); got != "ExecStart=\n" {
		t.Fatalf("空 ExecStart 渲染为 %q", got)
	}
}

// TestRenderExecStartEscapesSystemdSyntax 锁定最后一道防线：值里的 "$"、"%"
// 会被 systemd 当作环境变量展开 / 说明符，"\" 与引号会破坏 token 边界，
// 落单的单引号让 unit 加载失败。渲染结果必须让组件拿到的 argv 与输入逐字节一致。
func TestRenderExecStartEscapesSystemdSyntax(t *testing.T) {
	cases := []struct {
		name string
		arg  string
		want string
	}{
		{"dollar", "--token=$(SECRET)", `"--token=$$(SECRET)"`},
		{"percent specifier", "--name=%n", `"--name=%%n"`},
		{"lone percent", "--pct=50%", `"--pct=50%%"`},
		{"double quote", `--motd="hi"`, `"--motd=\"hi\""`},
		{"backslash", `--path=C:\dir`, `"--path=C:\\dir"`},
		{"single quote", "--msg='quoted'", `"--msg='quoted'"`},
		{"hash and semicolon stay literal", "--note=a#b;c", `"--note=a#b;c"`},
		{"binary is quoted too", "/opt/kube%1/bin", `"/opt/kube%%1/bin"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := quoteExecArg(tc.arg); got != tc.want {
				t.Fatalf("quoteExecArg(%q) = %s, want %s", tc.arg, got, tc.want)
			}
		})
	}
	got := renderExecStart("/usr/local/bin/etcd --name=%n --token=$T")
	want := "ExecStart=\"/usr/local/bin/etcd\" \\\n    \"--name=%%n\" \\\n    \"--token=$$T\"\n"
	if got != want {
		t.Fatalf("renderExecStart = %q, want %q", got, want)
	}
	// 每个参数都自成一行并带引号：转义不能引入新的空白或丢掉引号。
	if strings.Contains(got, "\n    --") {
		t.Fatalf("续行的参数必须带双引号:\n%s", got)
	}
}
