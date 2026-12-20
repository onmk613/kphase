package pack

import (
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
)

func TestDownloadProgressMessage(t *testing.T) {
	known := downloadProgressMessage("kubernetes-server", artifact.DownloadProgress{
		Completed: 50 << 20, Total: 100 << 20, Elapsed: 10 * time.Second,
	})
	for _, want := range []string{"50.0 MiB", "100.0 MiB", "50%", "5.0 MiB/s", "eta 10s"} {
		if !strings.Contains(known, want) {
			t.Errorf("进度缺少 %q: %s", want, known)
		}
	}
	unknown := downloadProgressMessage("tool", artifact.DownloadProgress{
		Completed: 1536, Total: -1, Elapsed: 2 * time.Second,
	})
	for _, want := range []string{"1.5 KiB", "768 B/s", "server did not provide total size"} {
		if !strings.Contains(unknown, want) {
			t.Errorf("未知总大小进度缺少 %q: %s", want, unknown)
		}
	}
	done := downloadProgressMessage("tool", artifact.DownloadProgress{
		Completed: 2 << 20, Total: 2 << 20, Elapsed: 2 * time.Second,
	})
	if !strings.Contains(done, "100%") || !strings.Contains(done, "average 1.0 MiB/s") {
		t.Errorf("完成进度文案 = %s", done)
	}
}

func TestDownloadProgressBarMessage(t *testing.T) {
	mid := downloadProgressBarMessage(artifact.DownloadProgress{
		Completed: 50 << 20, Total: 100 << 20, Elapsed: 10 * time.Second,
	})
	for _, want := range []string{"50%", "50.0 MiB / 100.0 MiB", "5.0 MiB/s", "remaining 10s"} {
		if !strings.Contains(mid, want) {
			t.Errorf("进度条缺少 %q: %s", want, mid)
		}
	}
	if strings.Contains(mid, "downloading") {
		t.Errorf("交互进度条不应重复长文件名/下载前缀（易在 80 列终端换行）：%s", mid)
	}
	done := downloadProgressBarMessage(artifact.DownloadProgress{
		Completed: 2 << 20, Total: 2 << 20, Elapsed: 2 * time.Second,
	})
	if !strings.Contains(done, "100%") || !strings.Contains(done, "avg 1.0 MiB/s") {
		t.Errorf("完成进度条 = %s", done)
	}
	unknown := downloadProgressBarMessage(artifact.DownloadProgress{
		Completed: 1536, Total: -1, Elapsed: 2 * time.Second,
	})
	if !strings.Contains(unknown, "total size unknown") || !strings.Contains(unknown, "1.5 KiB") {
		t.Errorf("总大小未知进度条 = %s", unknown)
	}
}
