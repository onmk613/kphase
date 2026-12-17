package safepath

import (
	"strings"
	"testing"
)

func TestAssertRemovable(t *testing.T) {
	ok := []string{
		"/etc/kubernetes",
		"/var/lib/etcd",
		"/var/lib/kubelet",
		"/usr/local/kphase",
		"/opt/kphase",
		"/data/etcd",
		"/etc/cni/net.d",
	}
	for _, p := range ok {
		if err := AssertRemovable(p); err != nil {
			t.Errorf("AssertRemovable(%q) = %v，期望放行", p, err)
		}
	}
	bad := map[string]string{
		"":                        "空路径",
		"relative/etcd":           "相对路径",
		"/":                       "根目录",
		"/etc":                    "系统目录",
		"/var/lib":                "系统目录",
		"/usr/local/bin":          "系统目录",
		"/data":                   "层级过浅",
		"/var/lib/etcd/../..":     "非规范路径",
		"/var/lib/etcd/":          "非规范路径",
		"/var/lib//etcd":          "非规范路径",
		"/var/lib/./etcd":         "非规范路径",
		"/etc/systemd":            "系统目录",
		"/etc/systemd/system":     "系统目录",
		"/etc/systemd/user":       "系统目录",
		"/lib/systemd/system":     "系统目录",
		"/usr/lib/systemd/system": "系统目录",
	}
	for p, want := range bad {
		err := AssertRemovable(p)
		if err == nil {
			t.Errorf("AssertRemovable(%q) 放行了，期望拒绝（%s）", p, want)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("AssertRemovable(%q) = %v，期望包含 %q", p, err, want)
		}
	}
}

func TestAssertKphaseHome(t *testing.T) {
	for _, p := range []string{"/usr/local/kphase", "/opt/kphase", "/var/lib/kp", "/data/kp/node1"} {
		if err := AssertKphaseHome(p); err != nil {
			t.Errorf("AssertKphaseHome(%q) = %v，期望放行", p, err)
		}
	}
	for _, p := range []string{"/etc", "/var/lib", "/opt/kp", "/data/kp"} {
		if err := AssertKphaseHome(p); err == nil {
			t.Errorf("AssertKphaseHome(%q) 放行了，期望拒绝", p)
		}
	}
}

func TestValidateUnitName(t *testing.T) {
	for _, n := range []string{"containerd.service", "my_runtime.socket", "a@b.timer", "docker.service"} {
		if err := ValidateUnitName(n); err != nil {
			t.Errorf("ValidateUnitName(%q) = %v，期望放行", n, err)
		}
	}
	for _, n := range []string{"", "../../etc", "foo/bar.service", "a b.service", "it's.service", ".hidden.service", "x..service", "noext", "x.txt"} {
		if err := ValidateUnitName(n); err == nil {
			t.Errorf("ValidateUnitName(%q) 放行了，期望拒绝", n)
		}
	}
}

func TestAssertUnitPath(t *testing.T) {
	if err := AssertUnitPath("/etc/systemd/system/containerd.service"); err != nil {
		t.Fatalf("合法 unit 路径被拒绝: %v", err)
	}
	for _, p := range []string{
		"/etc/systemd/system/../../etc",
		"/etc/systemd/system/sub/x.service",
		"/usr/lib/systemd/system/x.service",
		"/etc/systemd/system/",
	} {
		if err := AssertUnitPath(p); err == nil {
			t.Errorf("AssertUnitPath(%q) 放行了，期望拒绝", p)
		}
	}
}
