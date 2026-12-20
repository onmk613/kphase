package runtime

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/execx"
)

// CTRImageImporter 通过 containerd 的 ctr 二进制导入 OCI layout。
// kphase 不直接链接 containerd 客户端，而是复用节点上已经安装的 ctr。
// 造包（internal/pack）与节点侧（init/join 的 runtime phase）共用它。
type CTRImageImporter struct {
	// Namespace 是 containerd 命令空间（默认 k8s.io）。
	Namespace string
	// Address 是 ctr --address 的 socket 路径（例如 /run/containerd/containerd.sock）；
	// 空值不传，ctr 用 containerd 默认 socket。
	Address string
}

// Import 实现 ocilayout.Importer。
// ctr images import 只接受归档（docker-archive / oci-archive），不接受
// OCI layout 目录，因此先把 layout 打成 tar 再导入。
func (c CTRImageImporter) Import(ctx context.Context, layoutDir string, _ []string) error {
	// 只为给出可操作的错误提示做一次查找；真正执行统一走 execx（输出并入错误）。
	path, err := exec.LookPath("ctr")
	if err != nil {
		return fmt.Errorf("cannot find ctr: confirm containerd is installed and running first; %w", err)
	}
	ns := c.Namespace
	if ns == "" {
		ns = "k8s.io"
	}
	archive, cleanup, err := PackOCILayout(layoutDir)
	if err != nil {
		return err
	}
	defer cleanup()
	args := c.ctrArgs(ns, archive)
	if _, err := execx.Default().Run(ctx, path, args...); err != nil {
		return fmt.Errorf("ctr %s failed: %w", strings.Join(args, " "), err)
	}
	return nil
}

// ctrArgs 拼出 ctr images import 的参数：--address 在前（非默认 socket
// 必须显式指定，否则 ctr 会连到 containerd 默认 socket），namespace 固定。
func (c CTRImageImporter) ctrArgs(ns, archive string) []string {
	var args []string
	if addr := strings.TrimPrefix(strings.TrimSpace(c.Address), "unix://"); addr != "" {
		args = append(args, "--address", addr)
	}
	if ns == "" {
		ns = "k8s.io"
	}
	return append(args, "-n", ns, "images", "import", archive)
}

// PackOCILayout 把 OCI layout 目录打成临时 tar（oci-archive），返回路径与清理函数。
func PackOCILayout(dir string) (string, func(), error) {
	f, err := os.CreateTemp("", "kphase-oci-*.tar")
	if err != nil {
		return "", func() {}, fmt.Errorf("failed to create temporary archive: %w", err)
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	tw := tar.NewWriter(f)
	walkErr := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()
		_, err = io.Copy(tw, src)
		return err
	})
	if walkErr == nil {
		walkErr = tw.Close()
	} else {
		_ = tw.Close()
	}
	if err := f.Close(); err != nil && walkErr == nil {
		walkErr = err
	}
	if walkErr != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("failed to pack OCI layout %s: %w", dir, walkErr)
	}
	return f.Name(), cleanup, nil
}
