package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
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
				return fmt.Errorf("物料缺少 %s 的 BOM 版本：确认 BOM 与物料匹配", b.Component)
			}
			continue
		}
		src, err := p.locate(b)
		if err != nil {
			if b.Required {
				return err
			}
			report.Debugf("跳过可选的 %s：%v", b.Name, err)
			continue
		}
		written, err := installBinary(p.opts.installDir(), b, src)
		if err != nil {
			return fmt.Errorf("安装 %s 失败：%w；确认物料完整（%s）", b.Name, err, src)
		}
		if written {
			p.rewrote = true
			report.Debugf("已更新运行时二进制 %s", b.Name)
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
		return fmt.Errorf("写入 %s 失败：%w；确认 /etc/systemd/system 可写", unitPath, err)
	}
	if changed {
		p.rewrote = true
		report.Infof("已写入 %s", unitPath)
	}
	return nil
}

// locate 在物料目录中定位一个可执行文件。
func (p *containerdProvider) locate(b Binary) (string, error) {
	return locateBinary(p.opts.artifactDir(), b)
}

// locateBinary 在物料目录中定位一个可执行文件，并校验它与 meta 记录一致。
// meta.json 损坏时 fail-closed：不能静默退化成"不校验哈希"。
func locateBinary(root string, b Binary) (string, error) {
	m, err := artifact.LoadMetaOptional(root)
	if err != nil {
		return "", fmt.Errorf("%w（物料清单损坏，请用 `kphase bundle load <archive> --overwrite` 重新导入）", err)
	}
	ref, err := artifact.LocateBinary(root, m, b.Component, b.Name, b.Category)
	if err != nil {
		return "", fmt.Errorf("%w（物料不完整，请重新执行 `kphase bundle load <archive>` 导入 release %s 的完整物料）",
			err, orDefault(b.Version, "?"))
	}
	if err := ref.Verify(); err != nil {
		return "", fmt.Errorf("%w（请重新执行 `kphase bundle load <archive> --overwrite` 导入完整物料）", err)
	}
	return ref.Path, nil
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
		report.Debugf("containerd 配置无变化")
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
		return plan, fmt.Errorf("写入 containerd 配置失败：%w；确认 /etc/containerd 可写、/usr/local/kphase/backup 所在分区有空间", err)
	}

	switch plan.Decision {
	case DecisionRestart:
		if err := p.opts.services().Action(ctx, DefaultServiceName, "restart"); err != nil {
			return plan, fmt.Errorf("重启 containerd 失败：%w；请手工执行 systemctl restart containerd 并查看 journalctl -u containerd", err)
		}
		report.Infof("containerd 配置已更新，已重启 %s", DefaultServiceName)
	case DecisionReload:
		report.Infof("containerd 只有镜像仓库配置（certs.d）变化，热加载，不重启")
	}
	return plan, nil
}

// Status 实现 Provider：systemctl is-active + socket/containerd API 探测。
func (p *containerdProvider) Status(ctx context.Context) (Status, error) {
	return probe(ctx, p.opts, p.cfg)
}

// probe 是状态探测：systemctl is-active + socket + ctr API 探测。
// cfg 是本节点的运行时配置，用来确定 certs.d 下哪些 registry host 是受管的。
func probe(ctx context.Context, opts Options, cfg clusterconfig.RuntimeSpec) (Status, error) {
	st := Status{}
	active, err := opts.services().IsActive(ctx, DefaultServiceName)
	if err != nil {
		return st, fmt.Errorf("查询 %s 状态失败：%w；确认 systemd 可用（systemctl is-active %s）", DefaultServiceName, err, DefaultServiceName)
	}
	st.Running = active
	live, err := LiveSpec(opts.Paths, ManagedRegistryHosts(cfg))
	if err != nil {
		return st, err
	}
	st.ConfigHash = ConfigHash(ManagedFiles(live))
	if !st.Running {
		st.Message = fmt.Sprintf("%s 未运行", DefaultServiceName)
		return st, nil
	}
	socketPath := opts.Paths.Resolve(strings.TrimPrefix(DefaultCRISocket, "unix://"))
	if _, err := os.Stat(socketPath); err != nil {
		st.Running = false
		st.Message = fmt.Sprintf("%s 运行中，但 socket %s 不存在", DefaultServiceName, DefaultCRISocket)
		return st, nil
	}
	ctr := filepath.Join(opts.installDir(), "ctr")
	out, err := opts.commands().Run(ctx, ctr, "--address", socketPath, "version")
	if err != nil {
		if errors.Is(err, ErrCommandNotFound) {
			st.Message = fmt.Sprintf("%s 运行中，socket %s 存在（未找到 ctr，跳过 API 探测）", DefaultServiceName, DefaultCRISocket)
			return st, nil
		}
		return st, fmt.Errorf("ctr 查询 containerd API 失败：%w；确认运行时监听该 socket（journalctl -u %s）", err, DefaultServiceName)
	}
	// ctr version 的 stdout 里有 Server 版本，是排查"socket 在但 CRI 不通"的
	// 第一手信息，不能丢：记进 debug 日志。
	opts.reporter().Debugf("ctr version：%s", summarizeVersion(out))
	st.Message = fmt.Sprintf("%s 运行中，socket %s 正常应答", DefaultServiceName, DefaultCRISocket)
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
