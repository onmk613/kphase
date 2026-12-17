package cert

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

const (
	certTimerService = "kphase-cert-renew.service"
	certTimerUnit    = "kphase-cert-renew.timer"

	// CertRenewService / CertRenewUnit 是证书自动续期 timer 的 unit 名。
	// `kphase status` 用它们查询 unit 状态，避免两处各写一份字面量而漂移。
	CertRenewService = certTimerService
	CertRenewUnit    = certTimerUnit
)

const timerLong = `管理可选的证书自动续期 timer（systemd timer，不是常驻守护进程）。

timer 每天触发一次 ` + "`kphase cert renew`" + `：只续期进入窗口（默认 30 天）
或已过期的本机叶子证书，并重启受影响组件。续期失败会保留待重启标记，
下一次 timer 或人工 ` + "`kphase cert renew`" + ` 会重试。

只允许在已安装的 master 上安装（worker 没有 CA 私钥）。
`

func newCertTimerCmd(opts *options.GlobalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "timer",
		Short: "安装/移除证书自动续期 systemd timer",
		Long:  timerLong,
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newCertTimerInstallCmd(opts), newCertTimerRemoveCmd(opts))
	return cmd
}

func newCertTimerInstallCmd(opts *options.GlobalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "安装并启动 kphase-cert-renew.timer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCertTimerInstall(cmd.Context(), opts)
		},
	}
	return options.RequireRoot(options.Add(cmd, opts, options.ConfigFlag|options.DryRunFlag|options.DataDirFlag))
}

func newCertTimerRemoveCmd(opts *options.GlobalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "停止并删除 kphase-cert-renew.timer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCertTimerRemove(cmd.Context(), opts)
		},
	}
	return options.RequireRoot(options.Add(cmd, opts, options.DryRunFlag|options.DataDirFlag))
}

func runCertTimerInstall(ctx context.Context, opts *options.GlobalOptions) error {
	node, err := (&identity.Store{Dir: opts.Paths().Kphase()}).Load()
	if err != nil {
		return err
	}
	if node == nil {
		return fmt.Errorf("本机尚未安装：先执行 kphase init/join")
	}
	master := slices.Contains(node.Roles, "master")
	if !master {
		return fmt.Errorf("证书 timer 只能安装在 master 上（worker 没有 CA 私钥）")
	}
	cfgPath, exists := opts.ClusterConfigPath()
	if !exists {
		return fmt.Errorf("本机没有 cluster.yaml（%s）：先完成安装或显式给 -f", cfgPath)
	}
	// systemd 的工作目录是 /，显式传相对 -f 时必须先转绝对路径。
	cfgPath, err = filepath.Abs(cfgPath)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("解析 kphase 可执行路径失败: %w", err)
	}
	// --data-dir 必须透传给 timer：否则自定义数据目录的节点上，timer 跑的
	// `cert renew` 会去默认目录找 node.yaml/cluster.yaml，然后失败。
	service, timer := certTimerUnits(exe, cfgPath, opts.DataDir)
	servicePath := opts.Paths().Resolve("/etc/systemd/system/" + certTimerService)
	timerPath := opts.Paths().Resolve("/etc/systemd/system/" + certTimerUnit)

	if opts.DryRun {
		opts.ReporterOrDiscard().Infof("将写入 %s：\n%s", servicePath, service)
		opts.ReporterOrDiscard().Infof("将写入 %s：\n%s", timerPath, timer)
		opts.ReporterOrDiscard().Infof("将执行 systemctl daemon-reload && systemctl enable --now %s", certTimerUnit)
		return nil
	}
	// 两个 unit 文件作为一个单元落盘：timer 引用了 service，只写成功一个会留下
	// 一个 daemon-reload 时无法解析的半成品。
	if err := fsutil.WriteFilesAtomic(map[string]fsutil.FileContent{
		servicePath: {Data: []byte(service), Mode: 0o644},
		timerPath:   {Data: []byte(timer), Mode: 0o644},
	}); err != nil {
		return err
	}
	mgr := systemd.Manager{Timeout: 30 * time.Second}
	if err := mgr.DaemonReload(ctx); err != nil {
		return err
	}
	// 旧版本安装的 service 可能没有 -y（会一直取消续期）；重置 failed 状态，
	// 让 status --check 不把历史失败当成当前状态。它只是尽力而为的清理。
	if err := mgr.Action(ctx, certTimerService, "reset-failed"); err != nil {
		opts.ReporterOrDiscard().Debugf("reset-failed %s: %v", certTimerService, err)
	}
	// enable --now 把"设为开机启用"与"立即启动"合并为一次调用，避免在两次调用
	// 之间留下"已启用但没运行"的中间状态。
	if err := runSystemctl(ctx, mgr, "enable", "--now", certTimerUnit); err != nil {
		return err
	}
	opts.ReporterOrDiscard().Infof("已安装 %s：每天 03:17（±30m）执行 kphase cert renew", certTimerUnit)
	return nil
}

func runCertTimerRemove(ctx context.Context, opts *options.GlobalOptions) error {
	servicePath := opts.Paths().Resolve("/etc/systemd/system/" + certTimerService)
	timerPath := opts.Paths().Resolve("/etc/systemd/system/" + certTimerUnit)
	if opts.DryRun {
		opts.ReporterOrDiscard().Infof("将停止/禁用 %s 并删除 %s、%s", certTimerUnit, timerPath, servicePath)
		return nil
	}
	mgr := systemd.Manager{Timeout: 30 * time.Second}
	// 清理命令必须幂等：unit 文件本来就不存在时 systemctl 的失败只是噪音，记一条
	// Info 就继续；但 unit 确实安装着却停不掉/禁不掉时，错误不能丢——timer 还在
	// 运行时删掉 unit 文件，下一次触发就会报错，操作者需要知道要手工处理。
	installed := fsutil.FileExists(timerPath) || fsutil.FileExists(servicePath)
	var cleanup []string
	record := func(action string, err error) {
		if err == nil {
			return
		}
		opts.ReporterOrDiscard().Infof("%s %s：%v", action, certTimerUnit, err)
		if installed {
			cleanup = append(cleanup, fmt.Sprintf("%s: %v", action, err))
		}
	}
	record("停用", mgr.Action(ctx, certTimerUnit, "disable"))
	record("停止", mgr.Action(ctx, certTimerUnit, "stop"))
	if err := mgr.DaemonReload(ctx); err != nil {
		return err
	}
	for _, path := range []string{timerPath, servicePath} {
		if err := fsutil.RemoveIfExists(path); err != nil {
			return err
		}
	}
	if err := mgr.DaemonReload(ctx); err != nil {
		return err
	}
	opts.ReporterOrDiscard().Infof("已移除 %s", certTimerUnit)
	if len(cleanup) > 0 {
		return fmt.Errorf("%s 的 unit 文件已删除，但停止/禁用 timer 失败：%s；若它仍在运行请手工执行 systemctl stop %s",
			certTimerUnit, strings.Join(cleanup, "；"), certTimerUnit)
	}
	return nil
}

// runSystemctl 用 Manager 的执行器与超时运行一次 systemctl；Manager.Action 只接受
// 单个 action 词，"enable --now" 需要两个参数。
func runSystemctl(ctx context.Context, mgr systemd.Manager, args ...string) error {
	runner := mgr.Runner
	if runner == nil {
		runner = execx.Default()
	}
	if mgr.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, mgr.Timeout)
		defer cancel()
	}
	out, err := runner.Run(ctx, "systemctl", args...)
	if err != nil {
		return fmt.Errorf("systemctl %s 失败: %w（输出：%s）", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// systemdQuote 按 systemd.exec(5) 的规则给 ExecStart 的一个参数加引号：
// 双引号包裹，反斜杠与引号转义；% 与 $ 是 specifier/变量前缀，必须写成 %% 与 $$。
func systemdQuote(arg string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range arg {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '%':
			b.WriteString("%%")
		case '$':
			b.WriteString("$$")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// certTimerUnits 渲染 service/timer 文本。ExecStart 的路径按 systemd 规则加引号：
// 允许安装目录/配置路径包含空格；% 与 $ 必须转义成 %% 与 $$，否则 systemd 会把
// 它们当成 specifier/环境变量展开（strconv.Quote 不处理这两者，而且会用 Go 自己的
// \u 转义写非 ASCII 字符，systemd 不认）。dataDir 非空时透传 --data-dir。
func certTimerUnits(exe, configPath, dataDir string) (service, timer string) {
	execStart := fmt.Sprintf("%s cert renew -y -f %s", systemdQuote(exe), systemdQuote(configPath))
	if dataDir != "" {
		execStart += " --data-dir " + systemdQuote(dataDir)
	}
	service = fmt.Sprintf(`[Unit]
Description=kphase certificate renewal
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=%s
Nice=10
PrivateTmp=true
`, execStart)
	timer = fmt.Sprintf(`[Unit]
Description=Daily kphase certificate renewal

[Timer]
OnCalendar=*-*-* 03:17:00
RandomizedDelaySec=30m
AccuracySec=1h
Persistent=true
Unit=%s

[Install]
WantedBy=timers.target
`, certTimerService)
	return service, timer
}
