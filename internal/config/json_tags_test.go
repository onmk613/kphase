package config

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/jsonx"
)

// TestEmptyStructSectionsOmitted locks v2's omitempty behavior for nested
// structs: a struct that encodes as an empty object is omitted.
//
// GoLand reports "Omitempty has no effect on nested struct fields" from its v1
// semantics. v2 does honor omitempty for structs, and this test prevents a
// warning-driven switch to omitzero, which would emit empty sections such as
// "controllerManager": {} when the section contains a non-nil empty map.
func TestEmptyStructSectionsOmitted(t *testing.T) {
	c := &Cluster{}
	c.ControlPlane.ControllerManager.ExtraArgs = map[string]string{}

	data, err := jsonx.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "controllerManager") {
		t.Fatalf("empty controllerManager section must be omitted, got %s", data)
	}
	if strings.Contains(string(data), `"hooks"`) {
		t.Fatalf("empty hooks section must be omitted, got %s", data)
	}
}
