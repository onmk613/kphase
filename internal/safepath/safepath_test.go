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
		"":                        "empty path",
		"relative/etcd":           "relative path",
		"/":                       "root directory",
		"/etc":                    "system directory",
		"/var/lib":                "system directory",
		"/usr/local/bin":          "system directory",
		"/data":                   "too shallow",
		"/var/lib/etcd/../..":     "non-canonical path",
		"/var/lib/etcd/":          "non-canonical path",
		"/var/lib//etcd":          "non-canonical path",
		"/var/lib/./etcd":         "non-canonical path",
		"/etc/systemd":            "system directory",
		"/etc/systemd/system":     "system directory",
		"/etc/systemd/user":       "system directory",
		"/lib/systemd/system":     "system directory",
		"/usr/lib/systemd/system": "system directory",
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
