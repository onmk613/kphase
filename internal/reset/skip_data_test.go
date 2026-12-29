package reset

import (
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

// TestSkippedDataDirsAreNotValidatedOrDeleted：纯 master/外部 etcd 下配置里残留的
// kubelet/etcd/containerd 目录绝不是删除目标，即使它们本身不在 safepath 允许范围。
func TestSkippedDataDirsAreNotValidatedOrDeleted(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}.WithKphaseDir("/opt/kphase").
		WithDataDirs("/etc", "/home")
	opts := &Options{
		Paths:              paths,
		Purge:              true,
		SkipKubeletData:    true,
		SkipEtcdData:       true,
		SkipContainerdData: true,
		ContainerdDataDir:  "/var/lib",
	}
	got, err := opts.withDefaults()
	if err != nil {
		t.Fatalf("不生效的数据目录不应被校验: %v", err)
	}
	list, err := deletionList(got)
	if err != nil {
		t.Fatalf("deletionList: %v", err)
	}
	for _, skipped := range []string{paths.Kubelet(), paths.EtcdData(), paths.Resolve("/var/lib")} {
		if slices.Contains(list, skipped) {
			t.Errorf("不生效的数据目录不应进入删除清单: %s", skipped)
		}
	}
	if !slices.Contains(list, paths.Kubernetes()) || !slices.Contains(list, paths.Kphase()) {
		t.Fatalf("常规受管路径必须仍在删除清单: %v", list)
	}

	// 没有 skip 时，同样的非法路径仍在动手前被拒绝。
	bad := &Options{Paths: paths.WithDataDirs("/etc", "/home"), Purge: true}
	if _, err := bad.withDefaults(); err == nil {
		t.Fatal("未 skip 的非法数据目录必须被 safepath 拒绝")
	}
}

func TestDefaultDataDirsRemainInDeletionList(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}.WithKphaseDir("/opt/kphase").
		WithDataDirs("/data/kubelet", "/data/etcd")
	got, err := (&Options{Paths: paths}).withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	list, err := deletionList(got)
	if err != nil {
		t.Fatalf("deletionList: %v", err)
	}
	for _, want := range []string{paths.Kubelet(), paths.EtcdData()} {
		if !slices.Contains(list, want) {
			t.Errorf("默认行为必须仍删除数据目录 %s: %v", want, list)
		}
	}
	if !slices.Contains(list, paths.InstallIntent()) {
		t.Errorf("普通 reset 必须清除未完成 init 的续跑记录: %v", list)
	}
}
