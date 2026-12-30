package bundle

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
)

// readDigestSidecar 读取同目录的 .sha256（sha256sum 格式：<hex>  <file>）。
// 文件不存在返回 ("", nil)；读取失败或内容里找不到合法摘要返回错误——
// 调用方据此区分"没有 sidecar"与"sidecar 坏了"，后者不能静默跳过校验。
func readDigestSidecar(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		sum, err := artifact.NormalizeDigest(fields[0])
		if err != nil {
			return "", fmt.Errorf("%s: digest line %q is not a sha256 digest (expected sha256sum format: <64 hex chars>  <filename>)", path, line)
		}
		return sum, nil
	}
	return "", fmt.Errorf("%s has no digest line (expected sha256sum format: <64 hex chars>  <filename>)", path)
}

// printLoadResult 渲染 load 的结果；dryRun 只追加一行模式说明。
// 人类可读字段只维护一份，机器可读 payload 在 dry-run 与正式导入间二选一。
func printLoadResult(cmd *cobra.Command, opts *options.GlobalOptions, meta *artifact.Meta, dest, archive string, dryRun bool) error {
	var payload any = meta
	if dryRun {
		payload = map[string]any{
			"dryRun":     true,
			"release":    meta.Release,
			"material":   meta.Material(),
			"kubernetes": meta.Kubernetes,
			"os":         meta.OS,
			"arch":       meta.Arch,
			"dest":       dest,
			"archive":    archive,
			"files":      len(meta.Files),
			"images":     len(meta.Images),
			"size":       meta.TotalSize(),
		}
	}
	return utils.Print(cmd.OutOrStdout(), opts.Output, payload, func(w io.Writer) error {
		fields := map[string]string{
			"release":     meta.Release,
			"material":    meta.Material(),
			"kubernetes":  meta.Kubernetes,
			"platform":    meta.OS + "/" + meta.Arch,
			"artifactDir": dest,
			"archive":     archive,
			"files":       fmt.Sprintf("%d", len(meta.Files)),
			"images":      fmt.Sprintf("%d", len(meta.Images)),
			"size":        fmt.Sprintf("%.1f MiB", float64(meta.TotalSize())/(1<<20)),
		}
		if dryRun {
			fields["mode"] = "dry-run (artifact store not written)"
		}
		_, _ = fmt.Fprint(w, term.KeyValuesAligned(fields))
		return nil
	})
}
