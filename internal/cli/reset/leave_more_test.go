package reset

import (
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/constants"
)

func TestNewOptionsRequiresClusterCredential(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	if _, err := newLeaveOptions(opts, false, false, false, false, utils.NewClusterClient); err == nil {
		t.Fatal("没有 admin kubeconfig 时 NewOptions 必须失败")
	}
}
