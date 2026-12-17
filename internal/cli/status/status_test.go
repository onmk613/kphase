package status

import (
	"context"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/constants"
)

// TestCollectWithoutConfig 覆盖“配置缺失也能给出本机状态”的路径：
// status 不应因为读不到 cluster.yaml 就整体失败。
func TestCollectWithoutConfig(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	rep, err := collect(context.Background(), opts)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if rep.DataDir == "" {
		t.Fatal("DataDir 不能为空")
	}
	if !strings.Contains(rep.DataDir, opts.BasePaths.Root) {
		t.Fatalf("DataDir %q 未重定位到测试根", rep.DataDir)
	}
}
