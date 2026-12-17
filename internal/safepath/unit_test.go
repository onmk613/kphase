package safepath

import (
	"testing"
)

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
