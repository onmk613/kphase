package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bininstall"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// containerdProvider 是 kphase 托管的 containerd。
type containerdProvider struct {
	cfg  clusterconfig.RuntimeSpec
	opts Options
	// rewrote 记录最近一次 Install 是否改写了运行时二进制或 unit（见 InstallReporter）。
	// Install 与随后的判定在同一次 phase Run 里串行执行，不需要锁。
	rewrote bool
}

// InstallRewroteRuntime 实现 InstallReporter。
func (p *containerdProvider) InstallRewroteRuntime() bool { return p.rewrote }

// Name 实现 Provider。
func (p *containerdProvider) Name() string { return ComponentContainerd }

// Install 安装运行时二进制、CNI 插件和 unit；幂等。
func (p *containerdProvider) Install(_ context.Context) error {
	report := p.opts.reporter()
	p.rewrote = false
	for _, b := range Binaries(p.opts.BOM) {
		if b.Version == "" {
			if b.Required {
				return fmt.Errorf("offline artifacts are missing a BOM version for %s: confirm the BOM matches the artifacts", b.Component)
			}
			continue
		}
		ref, err := p.locate(b)
		if err != nil {
			if b.Required {
				return err
			}
			report.Debugf("skipping optional %s: %v", b.Name, err)
			continue
		}
		written, err := bininstall.Install(ref, LinkPath(p.opts.installDir(), b.Name))
		if err != nil {
			return fmt.Errorf("failed to install %s: %w; confirm the artifacts are complete (%s)", b.Name, err, ref.Path)
		}
		if written {
			p.rewrote = true
			report.Debugf("updated runtime binary %s", b.Name)
		}
	}

	if err := installCNIPlugins(p.opts); err != nil {
		return err
	}

	content, err := RenderUnit()
	if err != nil {
		return err
	}
	unitPath := p.opts.Paths.Resolve(UnitPath)
	changed, err := fsutil.WriteFileIfChanged(unitPath, content, 0o644)
	if err != nil {
		return fmt.Errorf("failed to write %s: %w; confirm /etc/systemd/system is writable", unitPath, err)
	}
	if changed {
		p.rewrote = true
		report.Infof("wrote %s", unitPath)
	}
	return nil
}

// locate 在物料目录中定位一个可执行文件。
func (p *containerdProvider) locate(b Binary) (artifact.BinaryRef, error) {
	return locateBinary(p.opts.artifactDir(), b)
}

// locateBinary 在物料目录中定位一个可执行文件，并校验它与 meta 记录一致。
// meta.json 损坏时 fail-closed：不能静默退化成"不校验哈希"。
func locateBinary(root string, b Binary) (artifact.BinaryRef, error) {
	m, err := artifact.LoadMetaOptional(root)
	if err != nil {
		return artifact.BinaryRef{}, fmt.Errorf("%w (artifact manifest is corrupted; re-import with `kphase bundle load <archive> --overwrite`)", err)
	}
	ref, err := bininstall.Locate(root, m, bininstall.Binary{Name: b.Name, Component: b.Component, Category: b.Category})
	if err != nil {
		var locateErr *bininstall.LocateError
		if errors.As(err, &locateErr) && locateErr.Stage == bininstall.StageVerify {
			return artifact.BinaryRef{}, fmt.Errorf("%w (re-run `kphase bundle load <archive> --overwrite` to import the complete artifacts)", locateErr.Err)
		}
		return artifact.BinaryRef{}, fmt.Errorf("%w (artifacts are incomplete; re-run `kphase bundle load <archive>` to import the complete artifacts for release %s)",
			err, orDefault(b.Version, "?"))
	}
	return ref, nil
}

// orDefault 在值为空时返回回退值（仅用于错误消息）。
func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// ApplyConfig 应用受管配置，返回重启/热加载判定。
func (p *containerdProvider) ApplyConfig(ctx context.Context, spec *render.Spec) (*Plan, error) {
	report := p.opts.reporter()
	desired := managedSpec(spec)

	// "变更前"只包含本次渲染结果涉及的 registry host（它来自配置里声明的
	// 仓库）：用户自建的仓库凭据不在受管范围，否则会被当成残留删除。
	current, err := LiveSpec(p.opts.Paths, managedHostsFromSpec(p.opts.Paths, spec))
	if err != nil {
		return nil, err
	}

	changes := render.ComputeChanges(current, desired)
	plan := &Plan{
		Decision: ClassifyChanges(configPath(p.opts.Paths), certsDir(p.opts.Paths), changes),
	}

	if len(changes) == 0 {
		report.Debugf("containerd configuration unchanged")
		return plan, nil
	}
	ts := fsutil.Timestamp(p.opts.now())
	backupRoot := p.opts.Paths.Backup()
	_, err = render.Apply(changes, render.ApplyOptions{
		BackupDir: backupRoot,
		Timestamp: ts,
		Reporter:  p.opts.Report,
	})
	if err != nil {
		return plan, fmt.Errorf("failed to write containerd configuration: %w; confirm /etc/containerd is writable and the partition containing /usr/local/kphase/backup has free space", err)
	}

	switch plan.Decision {
	case DecisionRestart:
		if err := p.opts.services().Action(ctx, DefaultServiceName, "restart"); err != nil {
			return plan, fmt.Errorf("failed to restart containerd: %w; manually run systemctl restart containerd and check journalctl -u containerd", err)
		}
		report.Infof("containerd configuration updated; restarted %s", DefaultServiceName)
	case DecisionReload:
		report.Infof("only containerd registry configuration (certs.d) changed; reloading without a restart")
	}
	return plan, nil
}

// Status 实现 Provider：systemctl is-active + socket/containerd API 探测。
func (p *containerdProvider) Status(ctx context.Context) (Status, error) {
	return probe(ctx, p.opts, p.cfg)
}

// MissingImages 实现 Provider：用一次 ctr images ls 核对 containerd 中实际
// 存在的镜像引用。数据目录重建、ctr images prune 或镜像 GC/误删之后 sentinel
// 仍可能存在，所以不能只信 sentinel。
func (p *containerdProvider) MissingImages(ctx context.Context, refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	checker := CTRImageChecker{
		Address:  p.opts.Paths.Resolve(strings.TrimPrefix(DefaultCRISocket, "unix://")),
		Path:     filepath.Join(p.opts.installDir(), "ctr"),
		Commands: p.opts.commands(),
	}
	return checker.MissingImages(ctx, refs)
}

// probe 是状态探测：systemctl is-active + socket + ctr API 探测。
// cfg 是本节点的运行时配置，用来确定 certs.d 下哪些 registry host 是受管的。
func probe(ctx context.Context, opts Options, cfg clusterconfig.RuntimeSpec) (Status, error) {
	st := Status{}
	active, err := opts.services().IsActive(ctx, DefaultServiceName)
	if err != nil {
		return st, fmt.Errorf("failed to query %s status: %w; confirm systemd is available (systemctl is-active %s)", DefaultServiceName, err, DefaultServiceName)
	}
	st.Running = active
	live, err := LiveSpec(opts.Paths, ManagedRegistryHosts(cfg))
	if err != nil {
		return st, err
	}
	st.ConfigHash = ConfigHash(ManagedFiles(live))
	if !st.Running {
		st.Message = fmt.Sprintf("%s is not running", DefaultServiceName)
		return st, nil
	}
	socketPath := opts.Paths.Resolve(strings.TrimPrefix(DefaultCRISocket, "unix://"))
	if _, err := os.Stat(socketPath); err != nil {
		st.Running = false
		st.Message = fmt.Sprintf("%s is running, but socket %s does not exist", DefaultServiceName, DefaultCRISocket)
		return st, nil
	}
	ctr := filepath.Join(opts.installDir(), "ctr")
	out, err := opts.commands().Run(ctx, ctr, "--address", socketPath, "version")
	if err != nil {
		if errors.Is(err, ErrCommandNotFound) {
			st.Message = fmt.Sprintf("%s is running and socket %s exists (ctr not found; skipping API probe)", DefaultServiceName, DefaultCRISocket)
			return st, nil
		}
		return st, fmt.Errorf("ctr failed to query the containerd API: %w; confirm the runtime is listening on that socket (journalctl -u %s)", err, DefaultServiceName)
	}
	// ctr version 的 stdout 里有 Server 版本，是排查"socket 在但 CRI 不通"的
	// 第一手信息，不能丢：记进 debug 日志。
	opts.reporter().Debugf("ctr version: %s", summarizeVersion(out))
	st.Message = fmt.Sprintf("%s is running and socket %s responds", DefaultServiceName, DefaultCRISocket)
	return st, nil
}

// summarizeVersion 提取 ctr version 输出的 Server 行（没有则取首个非空行）。
func summarizeVersion(out []byte) string {
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Server:") {
			return strings.TrimSpace(line)
		}
	}
	return strings.TrimSpace(string(out))
}

// RenderUnit 渲染 containerd.service 的内容。
// unit 用 Type=notify（与 containerd 上游的 containerd.service 一致）：containerd
// 就绪后会 sd_notify，`systemctl start/restart containerd` 因此只在它真正开始
// 服务后返回，而不是进程一 fork 就当作启动完成；配合 restart 判定可以避免
// "重启成功但 API 还没监听"的窗口。
func RenderUnit() ([]byte, error) {
	unit := render.SystemdUnit{
		Name:        DefaultUnitName,
		Description: "kphase managed containerd",
		ExecStart:   "/usr/local/bin/containerd",
		Wants:       []string{"network-online.target"},
		After:       []string{"network-online.target"},
		Restart:     "always",
		RestartSec:  "5",
		Type:        "notify",
		Extra: []string{
			// containerd 需要 overlay 模块；失败不阻塞（模块可能已内建）。
			"ExecStartPre=-/sbin/modprobe overlay",
			"Delegate=yes",
			"KillMode=process",
			"OOMScoreAdjust=-999",
		},
	}
	return []byte(unit.Render()), nil
}
