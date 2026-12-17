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
