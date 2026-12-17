package safepath

import (
	"testing"
)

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
