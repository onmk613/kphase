package hostinit

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Applier 是真实的主机应用器：文件、sysctl、内核模块、目录与命令。
// 它只做"动作"，不判断"该不该做"——那是 Plan 和 phase 的职责。
// 所有命令都通过 execx.Runner，可以替换为内存实现。
type Applier struct {
	// Runner 运行 systemctl / modprobe / sysctl。
	Runner execx.Runner
	// Timeout 限制普通主机命令（modprobe/systemctl 等）的执行时间。
	Timeout time.Duration
	// Report 接收进度消息。
	Report func(format string, args ...any)
}

// NewApplier 返回生产环境使用的 applier。
func NewApplier() *Applier {
	return &Applier{
		Runner:  execx.Default(),
		Timeout: 60 * time.Second,
	}
}

func (a *Applier) runner() execx.Runner {
	if a.Runner == nil {
		return execx.Default()
	}
	return a.Runner
}

// hookRunner 返回执行 hook 的运行器：注入的 Runner 优先，否则用 hostinit 的
// 进程组运行器（超时/取消时结束整棵进程树）。hook 的超时由 hostinit.runHook
// 通过 ctx 传入，这里不再叠加。
func (a *Applier) hookRunner() execx.Runner {
	if a.Runner != nil {
		return a.Runner
	}
	return hostinit.ProcessGroupRunner{}
}

func (a *Applier) report(format string, args ...any) {
	if a.Report != nil {
		a.Report(format, args...)
	}
}

func (a *Applier) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return a.runWithTimeout(ctx, a.Timeout, name, args...)
}

func (a *Applier) runWithTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return a.runner().Run(cctx, name, args...)
}

// WriteFile 实现 hostinit.Applier。
// 文件写入走 fsutil（无 ctx 变体）；统一接收 ctx 保证接口将来演进不用再改。
func (a *Applier) WriteFile(ctx context.Context, path string, content []byte, mode os.FileMode) error {
	_ = ctx
	if path == "" {
		return fmt.Errorf("hostinit: write path is empty")
	}
	changed, err := fsutil.WriteFileIfChanged(path, content, mode)
	if err != nil {
		return err
	}
	if changed {
		a.report("wrote %s", path)
	}
	return nil
}

// RemoveFile 实现 hostinit.Applier。
func (a *Applier) RemoveFile(ctx context.Context, path string) error {
	_ = ctx
	if err := fsutil.RemoveIfExists(path); err != nil {
		return err
	}
	a.report("removed %s", path)
	return nil
}

// Sysctl 实现 hostinit.Applier。
func (a *Applier) Sysctl(ctx context.Context, key, value string) error {
	if strings.ContainsAny(value, "\n\r\x00") {
		return fmt.Errorf("hostinit: sysctl %s value must not contain newline or NUL", key)
	}
	// 写入 /proc/sys 是原子的，避免 shell 解析带来的注入风险。
	path, err := sysctlPath(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		// 回退到 sysctl(8)：某些内核参数不支持直接写。
		if _, cmdErr := a.run(ctx, "sysctl", "-w", key+"="+value); cmdErr != nil {
			return fmt.Errorf("failed to set %s=%s: %w", key, value, cmdErr)
		}
	}
	a.report("set sysctl %s=%s", key, value)
	return nil
}

// sysctlPath 把 sysctl 键映射到 /proc/sys 下的路径，并再次确认没有越界。
// 配置校验已经拒绝 ".."，这里是纵深防御：即使未来新增了绕过校验的调用方，
// 也不会把 root 可写路径拼到 /proc/sys 之外。
func sysctlPath(key string) (string, error) {
	if err := clusterconfig.ValidateSysctlKey(key); err != nil {
		return "", fmt.Errorf("hostinit: %w", err)
	}
	clean := path.Clean("/proc/sys/" + strings.ReplaceAll(key, ".", "/"))
	if !strings.HasPrefix(clean, "/proc/sys/") {
		return "", fmt.Errorf("hostinit: sysctl key %q resolves to path %q outside /proc/sys", key, clean)
	}
	return clean, nil
}

// ReadSysctl 实现 hostinit.SysctlReader。
func (a *Applier) ReadSysctl(ctx context.Context, key string) (string, error) {
	_ = ctx
	path, err := sysctlPath(key)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// LoadModule 实现 hostinit.Applier。
func (a *Applier) LoadModule(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("hostinit: module name is empty")
	}
	if _, err := a.run(ctx, "modprobe", name); err != nil {
		return err
	}
	a.report("loaded kernel module %s", name)
	return nil
}

// RunCommand 实现 hostinit.Applier：执行外部命令（目前只用于 hook）。
// 不叠加自己的超时——hook 的超时由 hostinit.runHook 通过 ctx 传入，
// 进程组由 hookRunner 负责，超时时结束整棵进程树而不是只杀掉 sh。
// 日志里只写程序名：hook 命令全文可能含凭据。
func (a *Applier) RunCommand(ctx context.Context, name string, args ...string) error {
	if name == "" {
		return fmt.Errorf("hostinit: command is empty")
	}
	if _, err := a.hookRunner().Run(ctx, name, args...); err != nil {
		return err
	}
	a.report("ran %s", name)
	return nil
}

// MakeDir 实现 hostinit.DirMaker：创建目录并把已存在目录的权限位收敛到 mode
// （os.MkdirAll 对已存在目录不改权限，/etc/kubernetes/pki 这类 0700 目录会漂移）。
func (a *Applier) MakeDir(ctx context.Context, path string, mode os.FileMode) error {
	_ = ctx
	if err := fsutil.EnsureDir(path, mode); err != nil {
		return err
	}
	a.report("created directory %s", path)
	return nil
}

// ModuleLoaded 实现 hostinit.ModuleProbe：看 /sys/module/<name> 是否存在
// （内建模块同样出现在这里）。这是只读探测，Check 不会加载模块。
func (a *Applier) ModuleLoaded(_ context.Context, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	clean := path.Clean("/sys/module/" + name)
	if !strings.HasPrefix(clean, "/sys/module/") {
		return false, nil
	}
	info, err := os.Stat(clean)
	if err != nil {
		return false, nil
	}
	return info.IsDir(), nil
}

// FileMode 实现 hostinit.FileStatter：读取文件当前权限位（不跟随软链）。
func (a *Applier) FileMode(_ context.Context, path string) (os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode().Perm(), nil
}

// ReadFile 实现 hostinit.FileReader。
func (a *Applier) ReadFile(ctx context.Context, path string) ([]byte, error) {
	_ = ctx
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Plan 用 hostinit.EntryAbsent 表示"不存在"。
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	return data, nil
}
