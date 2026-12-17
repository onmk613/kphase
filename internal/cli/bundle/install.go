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
			return "", fmt.Errorf("%s 的摘要行 %q 不是 sha256（期望 sha256sum 格式：<64 位十六进制>  <文件名>）", path, line)
		}
		return sum, nil
	}
	return "", fmt.Errorf("%s 里没有摘要行（期望 sha256sum 格式：<64 位十六进制>  <文件名>）", path)
}

// printLoadResult 渲染 load 的结果；dryRun 只追加一行模式说明。
// 人类可读字段只维护一份，机器可读 payload 在 dry-run 与正式导入间二选一。
func printLoadResult(cmd *cobra.Command, opts *options.GlobalOptions, meta *artifact.Meta, dest, archive string, dryRun bool) error {
	var payload any = meta
	if dryRun {
		payload = map[string]any{
			"dryRun":     true,
			"release":    meta.Release,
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
			"release":    meta.Release,
			"kubernetes": meta.Kubernetes,
			"平台":         meta.OS + "/" + meta.Arch,
			"物料目录":       dest,
			"归档":         archive,
			"文件数":        fmt.Sprintf("%d", len(meta.Files)),
			"镜像数":        fmt.Sprintf("%d", len(meta.Images)),
			"物料大小":       fmt.Sprintf("%.1f MiB", float64(meta.TotalSize())/(1<<20)),
		}
		if dryRun {
			fields["模式"] = "dry-run（未写入物料库）"
		}
		_, _ = fmt.Fprint(w, term.KeyValuesAligned(fields))
		return nil
	})
}
