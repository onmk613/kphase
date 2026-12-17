package initcmd

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/constants"
)

func TestLoadInitClusterRequiresFile(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	if _, err := loadInitCluster(opts); err == nil || !strings.Contains(err.Error(), "cluster.yaml") {
		t.Fatalf("无 cluster.yaml 的 init 必须报错: %v", err)
	}
}
