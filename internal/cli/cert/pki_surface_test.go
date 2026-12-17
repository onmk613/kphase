package cert_test

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/cert"
	"github.com/onmk613/kphase/internal/cli/options"
)

// TestPkiSubgroupRegistersIssueAndShow 固定 `kphase cert pki` 的子命令面。
func TestPkiSubgroupRegistersIssueAndShow(t *testing.T) {
	cmd := cert.New(options.Default())
	var pkiCmd *cobra.Command
	for _, c := range cmd.Commands() {
		if c.Name() == "pki" {
			pkiCmd = c
			break
		}
	}
	if pkiCmd == nil {
		t.Fatal("cert 缺少 pki 子命令组")
	}
	names := map[string]bool{}
	for _, c := range pkiCmd.Commands() {
		names[c.Name()] = true
	}
	for _, want := range []string{"issue", "show"} {
		if !names[want] {
			t.Errorf("cert pki 缺少子命令 %s（实际 %v）", want, names)
		}
	}
}
