package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

const (
	testPauseRef   = "registry.k8s.io/pause:3.10.2"
	testCoreDNSRef = "registry.k8s.io/coredns/coredns:v1.11.3"
)

// TestCTRImageCheckerReportsMissingImages 固定：一次 ctr images ls 批量核对引用，
// 缺失的引用按输入顺序返回，并显式带上 --address 与 k8s.io namespace。
func TestCTRImageCheckerReportsMissingImages(t *testing.T) {
	cmd := &fakeRunner{fn: func(string, []string) ([]byte, error) {
		return []byte(testPauseRef + "\n"), nil
	}}
	checker := CTRImageChecker{Address: "unix:///run/containerd/containerd.sock", Commands: cmd}
	missing, err := checker.MissingImages(context.Background(), []string{testPauseRef, testCoreDNSRef})
	if err != nil {
		t.Fatalf("MissingImages: %v", err)
	}
	if !slices.Equal(missing, []string{testCoreDNSRef}) {
		t.Fatalf("缺失引用 = %v，期望 [%s]", missing, testCoreDNSRef)
	}
	want := []string{"ctr", "--address", "/run/containerd/containerd.sock", "-n", "k8s.io", "images", "ls", "-q"}
	if got := cmd.lastCall(); !slices.Equal(got, want) {
		t.Fatalf("ctr 调用 = %v，期望 %v", got, want)
	}
}

// TestCTRImageCheckerAllPresentAndNoRefs 固定：全部存在时返回空；引用为空时
// 直接返回，不再启动 ctr 进程（普通 Check 的快速路径）。
func TestCTRImageCheckerAllPresentAndNoRefs(t *testing.T) {
	calls := 0
	cmd := &fakeRunner{fn: func(string, []string) ([]byte, error) {
		calls++
		return []byte("\n" + testPauseRef + "\nother-image:latest\n"), nil
	}}
	checker := CTRImageChecker{Commands: cmd}
	missing, err := checker.MissingImages(context.Background(), []string{testPauseRef, testPauseRef})
	if err != nil {
		t.Fatalf("MissingImages: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("全部存在时不应报告缺失：%v", missing)
	}
	if calls != 1 {
		t.Fatalf("重复引用只应触发一次 ctr 调用，实际 %d 次", calls)
	}
	if missing, err := checker.MissingImages(context.Background(), nil); err != nil || len(missing) != 0 {
		t.Fatalf("空引用应直接视为无需核对：missing=%v err=%v", missing, err)
	}
	if calls != 1 {
		t.Fatalf("空引用不应执行 ctr，实际调用 %d 次", calls)
	}
}

// TestCTRImageCheckerQueryFailureIsError 固定：查询失败返回 error（绝不能
// 当成“全部存在”）；空列表意味着所有期望引用都缺失。
func TestCTRImageCheckerQueryFailureIsError(t *testing.T) {
	failing := &fakeRunner{fn: func(string, []string) ([]byte, error) {
		return nil, errors.New("ctr: containerd socket unreachable")
	}}
	checker := CTRImageChecker{Commands: failing}
	missing, err := checker.MissingImages(context.Background(), []string{testPauseRef})
	if err == nil {
		t.Fatal("ctr 查询失败必须返回 error")
	}
	if missing != nil {
		t.Fatalf("查询失败时不应给出缺失列表：%v", missing)
	}

	empty := &fakeRunner{fn: func(string, []string) ([]byte, error) { return nil, nil }}
	checker = CTRImageChecker{Commands: empty}
	missing, err = checker.MissingImages(context.Background(), []string{testPauseRef})
	if err != nil {
		t.Fatalf("空列表不是查询失败: %v", err)
	}
	if !slices.Equal(missing, []string{testPauseRef}) {
		t.Fatalf("空列表应报告所有引用缺失，实际 %v", missing)
	}
}

// TestContainerdProviderMissingImagesUsesCTRList 固定 Provider 走安装目录里的
// ctr、解析后的 socket，并且 namespace 固定 k8s.io。
func TestContainerdProviderMissingImagesUsesCTRList(t *testing.T) {
	root := t.TempDir()
	cmd := &fakeRunner{fn: func(string, []string) ([]byte, error) {
		return []byte(testPauseRef + "\n"), nil
	}}
	prov := newTestContainerdProvider(t, containerdOptions(root, newFakeServices(), cmd))
	missing, err := prov.MissingImages(context.Background(), []string{testPauseRef, testCoreDNSRef})
	if err != nil {
		t.Fatalf("MissingImages: %v", err)
	}
	if !slices.Equal(missing, []string{testCoreDNSRef}) {
		t.Fatalf("缺失引用 = %v，期望 [%s]", missing, testCoreDNSRef)
	}
	paths := constants.Paths{Root: root}
	want := []string{
		filepath.Join(root, "usr", "local", "bin", "ctr"),
		"--address", paths.Resolve(strings.TrimPrefix(DefaultCRISocket, "unix://")),
		"-n", "k8s.io", "images", "ls", "-q",
	}
	if got := cmd.lastCall(); !slices.Equal(got, want) {
		t.Fatalf("ctr 调用 = %v，期望 %v", got, want)
	}
}

// TestContainerdProviderMissingImagesPropagatesQueryError 固定 Provider 不吞查询错误。
func TestContainerdProviderMissingImagesPropagatesQueryError(t *testing.T) {
	root := t.TempDir()
	cmd := &fakeRunner{fn: func(string, []string) ([]byte, error) {
		return nil, errors.New("containerd unavailable")
	}}
	prov := newTestContainerdProvider(t, containerdOptions(root, newFakeServices(), cmd))
	missing, err := prov.MissingImages(context.Background(), []string{testPauseRef})
	if err == nil {
		t.Fatal("containerd 查询失败必须返回 error")
	}
	if missing != nil {
		t.Fatalf("查询失败时不应给出缺失列表：%v", missing)
	}
}

// TestCTRImageImporterUsesInjectedCommands 固定 importer 也能注入 CommandRunner，
// 无 root 单测不需要真实 ctr/containerd。
func TestCTRImageImporterUsesInjectedCommands(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "oci-layout"), `{"imageLayoutVersion":"1.0.0"}`, 0o644)
	cmd := &fakeRunner{}
	imp := CTRImageImporter{Address: "unix:///run/containerd/containerd.sock", Commands: cmd}
	if err := imp.Import(context.Background(), dir, nil); err != nil {
		t.Fatalf("Import: %v", err)
	}
	got := cmd.lastCall()
	wantPrefix := []string{"ctr", "--address", "/run/containerd/containerd.sock", "-n", "k8s.io", "images", "import"}
	if len(got) != len(wantPrefix)+1 || !slices.Equal(got[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("ctr 调用 = %v，期望前缀 %v 加临时归档路径", got, wantPrefix)
	}
}
