package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/phase"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
)

// TestPhaseCRITimeoutNamesSocket CRI 始终无应答时有界超时，错误里带 socket。
func TestPhaseCRITimeoutNamesSocket(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(root, installDir)
	fp.statusErr = errors.New("dial unix /run/containerd/containerd.sock: connect: no such file or directory")
	svc := newPhaseServices()

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		WaitKnobs: phase.WaitKnobs{
			Sleep:    func(time.Duration) {},
			Timeout:  5 * time.Millisecond,
			Interval: time.Millisecond,
		},
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	err := p.Run(ctx, c)
	if err == nil {
		t.Fatal("CRI 无应答时应超时报错")
	}
	msg := err.Error()
	for _, want := range []string{kphaseruntime.DefaultCRISocket, "did not respond within", "journalctl", "/var/lib/containerd"} {
		if !strings.Contains(msg, want) {
			t.Errorf("超时错误应包含 %q: %v", want, msg)
		}
	}
	if n := fp.callCount("status"); n == 0 || n > 10 {
		t.Errorf("等待应有界且至少探测一次，实际 %d 次", n)
	}
}
