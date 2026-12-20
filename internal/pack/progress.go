package pack

import (
	"fmt"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
)

// downloadProgressMessage 渲染一行下载进度。调用方走 Reporter，因此在
// --output json/yaml 时它仍会被 Console 重定向到 stderr，不污染机器输出。
func downloadProgressMessage(label string, p artifact.DownloadProgress) string {
	var speed float64
	if p.Elapsed > 0 {
		speed = float64(p.Completed) / p.Elapsed.Seconds()
	}
	rate := formatProgressBytes(int64(speed)) + "/s"
	elapsed := p.Elapsed.Round(time.Second)

	if p.Total < 0 {
		return fmt.Sprintf("downloading %s: %s downloaded, %s, elapsed %s (server did not provide total size)",
			label, formatProgressBytes(p.Completed), rate, elapsed)
	}
	if p.Total == 0 {
		return fmt.Sprintf("downloading %s: %s / %s (100%%), %s, elapsed %s",
			label, formatProgressBytes(p.Completed), formatProgressBytes(p.Total), rate, elapsed)
	}
	percent := float64(p.Completed) * 100 / float64(p.Total)
	if percent > 100 {
		percent = 100
	}
	if p.Completed >= p.Total {
		return fmt.Sprintf("downloading %s: %s / %s (100%%), average %s, elapsed %s",
			label, formatProgressBytes(p.Completed), formatProgressBytes(p.Total), rate, elapsed)
	}
	eta := "unknown"
	if speed > 0 {
		eta = time.Duration(float64(p.Total-p.Completed) / speed * float64(time.Second)).Round(time.Second).String()
	}
	return fmt.Sprintf("downloading %s: %s / %s (%.0f%%), %s, elapsed %s, eta %s",
		label, formatProgressBytes(p.Completed), formatProgressBytes(p.Total), percent,
		rate, elapsed, eta)
}

// downloadProgressBarMessage 是交互终端里的单行进度（不带文件名，避免在
// 80 列终端中换行后 \r 无法清除上一整行）。前面的 “下载 <name>” 行已经
// 给出了文件名。
func downloadProgressBarMessage(p artifact.DownloadProgress) string {
	var speed float64
	if p.Elapsed > 0 {
		speed = float64(p.Completed) / p.Elapsed.Seconds()
	}
	rate := formatProgressBytes(int64(speed)) + "/s"
	elapsed := p.Elapsed.Round(time.Second)
	if p.Total < 0 {
		return fmt.Sprintf("downloaded %s  %s  elapsed %s (total size unknown)",
			formatProgressBytes(p.Completed), rate, elapsed)
	}
	const width = 20
	percent := float64(0)
	if p.Total > 0 {
		percent = float64(p.Completed) * 100 / float64(p.Total)
		if percent > 100 {
			percent = 100
		}
	}
	filled := int(percent / 100 * float64(width))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	if p.Completed >= p.Total {
		return fmt.Sprintf("[%s] 100%%  %s  avg %s  elapsed %s",
			bar, formatProgressBytes(p.Total), rate, elapsed)
	}
	eta := "unknown"
	if speed > 0 {
		eta = time.Duration(float64(p.Total-p.Completed) / speed * float64(time.Second)).Round(time.Second).String()
	}
	return fmt.Sprintf("[%s] %.0f%%  %s / %s  %s  remaining %s",
		bar, percent, formatProgressBytes(p.Completed), formatProgressBytes(p.Total), rate, eta)
}

// formatProgressBytes 把字节数渲染成 KiB/MiB/GiB 的紧凑形式。
func formatProgressBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	unit := 0
	value /= 1024
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
