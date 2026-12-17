package hostinit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/output"
)

// fakeApplier 是内存中的主机。
type fakeApplier struct {
	files    map[string][]byte
	sysctls  map[string]string
	modules  []string
	commands []string
	// ops 记录全部会改主机的动作（写文件/sysctl/模块/命令），供断言"只做了该做的"。
	ops     []string
	failOn  string
	written map[string]int
}

func newFakeApplier() *fakeApplier {
	return &fakeApplier{files: map[string][]byte{}, sysctls: map[string]string{}, written: map[string]int{}}
}

func (f *fakeApplier) opsReset() { f.ops = nil }

func (f *fakeApplier) WriteFile(_ context.Context, path string, content []byte, _ os.FileMode) error {
	if f.failOn == "write" {
		return errors.New("read-only filesystem")
	}
	f.ops = append(f.ops, "write:"+path)
	f.written[path]++
	f.files[path] = append([]byte(nil), content...)
	return nil
}

func (f *fakeApplier) RemoveFile(_ context.Context, path string) error {
	f.ops = append(f.ops, "remove:"+path)
	delete(f.files, path)
	return nil
}

func (f *fakeApplier) Sysctl(_ context.Context, k, v string) error {
	f.ops = append(f.ops, "sysctl:"+k)
	f.sysctls[k] = v
	return nil
}
func (f *fakeApplier) LoadModule(_ context.Context, name string) error {
	f.ops = append(f.ops, "module:"+name)
	f.modules = append(f.modules, name)
	return nil
}
func (f *fakeApplier) RunCommand(_ context.Context, name string, args ...string) error {
	f.ops = append(f.ops, "cmd:"+strings.Join(args, " "))
	f.commands = append(f.commands, name+" "+strings.Join(args, " "))
	return nil
}
func (f *fakeApplier) ReadFile(_ context.Context, path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return data, nil
}
func (f *fakeApplier) MakeDir(context.Context, string, os.FileMode) error { return nil }

// ModuleLoaded 实现 hostinit.ModuleProbe：执行过 LoadModule 的模块视为已加载。
func (f *fakeApplier) ModuleLoaded(_ context.Context, name string) (bool, error) {
	if slices.Contains(f.modules, name) {
		return true, nil
	}
	return false, nil
}
func (f *fakeApplier) ReadSysctl(_ context.Context, k string) (string, error) {
	if v, ok := f.sysctls[k]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}

func testContext(t *testing.T) *phase.Context {
	t.Helper()
	cluster := &clusterconfig.Cluster{}
	cluster.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	cluster.Node.Host.KernelModules = []string{"overlay", "br_netfilter"}
	cluster.Node.Host.Sysctls = map[string]string{"net.ipv4.ip_forward": "1"}
	clusterconfig.SetDefaults(cluster)
	host, _ := cluster.Cluster.Hosts.FindHost("m1")
	return &phase.Context{
		Cluster: cluster, Host: host, BOM: bom.MustLoad(),
		Paths: constants.Paths{Root: t.TempDir()}, Release: bom.MustLoad().Release,
		Report: output.Discard(), Now: time.Now,
	}
}

func countCommand(ap *fakeApplier, want string) int {
	n := 0
	for _, c := range ap.commands {
		if c == want {
			n++
		}
	}
	return n
}

func hookDigestOf(command string) string {
	h := sha256.Sum256([]byte(command))
	return "sha256:" + hex.EncodeToString(h[:])
}

// stepPaths 返回步骤中所有需要重定位的绝对路径字段。
func stepPaths(st hostinit.Step) []string {
	switch p := st.Payload.(type) {
	case hostinit.FilePayload:
		return []string{p.Path}
	case hostinit.DirPayload:
		return []string{p.Path}
	default:
		return nil
	}
}

type blockingRunner struct{}

func (blockingRunner) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
