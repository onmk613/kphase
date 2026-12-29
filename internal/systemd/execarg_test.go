package systemd

import "testing"

// TestExecArgEscapesSystemdSyntax 锁定 ExecStart 参数的转义规则：值里的 "$"、"%"
// 会被 systemd 当作环境变量展开 / 说明符，"\" 与单双引号会破坏 token 边界。
// 无空白参数不加外层双引号；含空白或为空时必须保留双引号。
func TestExecArgEscapesSystemdSyntax(t *testing.T) {
	cases := []struct {
		name string
		arg  string
		want string
	}{
		{"dollar", "--token=$(SECRET)", `--token=$$(SECRET)`},
		{"percent specifier", "--name=%n", `--name=%%n`},
		{"lone percent", "--pct=50%", `--pct=50%%`},
		{"double quote", `--motd="hi"`, `--motd=\"hi\"`},
		{"backslash", `--path=C:\dir`, `--path=C:\\dir`},
		{"single quote", "--msg='quoted'", `--msg=\'quoted\'`},
		{"hash and semicolon stay literal", "--note=a#b;c", `--note=a#b;c`},
		{"semicolon-only argument is escaped", ";", `\;`},
		{"binary is escaped too", "/opt/kube%1/bin", `/opt/kube%%1/bin`},
		{"whitespace is quoted", "/opt/kube mono/bin", `"/opt/kube mono/bin"`},
		{"empty argument is quoted", "", `""`},
		{"quoted dollar and percent", "/srv/$data 100%", `"/srv/$$data 100%%"`},
		{"quoted double quote", "a \"b\"", `"a \"b\""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExecArg(tc.arg); got != tc.want {
				t.Fatalf("ExecArg(%q) = %s, want %s", tc.arg, got, tc.want)
			}
		})
	}
}
