package artifact

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/util/fsutil"
)

func TestDownloadToFile(t *testing.T) {
	body := []byte("archive bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bundle.tar.zst" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "nested", "bundle.tar.zst")
	sum, n, err := DownloadToFileWithProgress(context.Background(), NewHTTPDownloader(), srv.URL+"/bundle.tar.zst", dest, nil)
	if err != nil {
		t.Fatalf("DownloadToFileWithProgress: %v", err)
	}
	if n != int64(len(body)) {
		t.Fatalf("size = %d, want %d", n, len(body))
	}
	if sum != fsutil.SHA256Bytes(body) {
		t.Fatalf("digest = %s", sum)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(body) {
		t.Fatalf("content = %q, err = %v", got, err)
	}
}

// TestDownloadToFileReportsContentLengthAndProgress 固定下载进度：
// 有 Content-Length 时进度回调能给出 Total，最终 Completed 等于实际字节数。
func TestDownloadToFileReportsContentLengthAndProgress(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 8192)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	var events []DownloadProgress
	_, n, err := DownloadToFileWithProgress(context.Background(), NewHTTPDownloader(),
		srv.URL+"/archive", filepath.Join(t.TempDir(), "archive"), func(p DownloadProgress) {
			events = append(events, p)
		})
	if err != nil || n != int64(len(body)) {
		t.Fatalf("DownloadToFileWithProgress: n=%d err=%v", n, err)
	}
	if len(events) < 2 || events[0].Completed != 0 || events[0].Total != int64(len(body)) {
		t.Fatalf("初始进度应包含 0 与 Content-Length：%+v", events)
	}
	last := events[len(events)-1]
	if last.Completed != int64(len(body)) || last.Total != int64(len(body)) {
		t.Fatalf("最终进度 = %+v", last)
	}
}

func TestDownloadToFileHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	_, _, err := DownloadToFileWithProgress(context.Background(), NewHTTPDownloader(), srv.URL+"/missing", filepath.Join(t.TempDir(), "x"), nil)
	if err == nil {
		t.Fatal("404 must fail")
	}
}

// TestDownloadRejectsPlainHTTP：非回环的 http 在发请求之前就必须被拒绝。
func TestDownloadRejectsPlainHTTP(t *testing.T) {
	for _, raw := range []string{"http://example.com/x.tar.gz", "http://10.0.0.1/x", "HTTP://mirror.internal/x"} {
		_, err := NewHTTPDownloader().Download(context.Background(), raw)
		if err == nil || !strings.Contains(err.Error(), "plaintext http") {
			t.Errorf("Download(%q) err = %v，期望拒绝明文 http", raw, err)
		}
	}
	// 显式放行后协议检查通过（请求本身会因网络不可达失败，但不是被策略拒绝）。
	if _, err := (&HTTPDownloader{AllowInsecure: true}).Download(context.Background(), "http://127.0.0.1:1/x"); err == nil || strings.Contains(err.Error(), "plaintext http") {
		t.Errorf("AllowInsecure 下不应再被策略拒绝: %v", err)
	}
}

// TestCheckURL 锁定协议策略：https 放行；http 仅回环（127.0.0.0/8、::1、localhost）
// 或 AllowInsecure；其它协议一律拒绝。
func TestCheckURL(t *testing.T) {
	mustParse := func(s string) *url.URL {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	allow := map[string]bool{
		"https://example.com/x":          true,
		"http://127.0.0.1:8080/x":        true,
		"http://127.0.0.2/x":             true,
		"http://[::1]:8080/x":            true,
		"http://localhost/x":             true,
		"http://LOCALHOST:1234/x":        true,
		"http://example.com/x":           false,
		"http://192.168.1.1/x":           false,
		"http://localhost.example.com/x": false,
		"ftp://127.0.0.1/x":              false,
		"file:///etc/passwd":             false,
	}
	for raw, want := range allow {
		err := checkURL(mustParse(raw), false)
		if (err == nil) != want {
			t.Errorf("checkURL(%q) err = %v，期望放行=%v", raw, err, want)
		}
	}
	if err := checkURL(mustParse("http://example.com/x"), true); err != nil {
		t.Errorf("AllowInsecure 应放行 http: %v", err)
	}
	if err := checkURL(mustParse("ftp://example.com/x"), true); err == nil {
		t.Error("AllowInsecure 不应放行 https/http 之外的协议")
	}
}

// TestDownloadRejectsRedirectToPlainHTTP：回环 http 的响应不能把下载重定向到
// 公网明文地址——策略对每一跳都生效。
func TestDownloadRejectsRedirectToPlainHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/evil", http.StatusFound)
	}))
	defer srv.Close()
	_, err := NewHTTPDownloader().Download(context.Background(), srv.URL+"/x")
	if err == nil || !strings.Contains(err.Error(), "plaintext http") {
		t.Fatalf("err = %v，期望重定向目标被协议策略拒绝", err)
	}
}

// TestDownloadRejectsHTTPSDowngrade：https → http 的重定向必须被拒绝，即使目标
// 是回环地址（否则任何中间盒都能把 TLS 下载降级成明文）。
func TestDownloadRejectsHTTPSDowngrade(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("downgraded"))
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/x", http.StatusFound)
	}))
	defer tls.Close()
	d := &HTTPDownloader{Client: tls.Client()}
	_, err := d.Download(context.Background(), tls.URL+"/x")
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("err = %v，期望 https→http 降级被拒绝", err)
	}
}

// TestDownloadLimitsRedirects：最多 5 跳。
func TestDownloadLimitsRedirects(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+r.URL.Path+"x", http.StatusFound)
	}))
	defer srv.Close()
	_, err := NewHTTPDownloader().Download(context.Background(), srv.URL+"/")
	if err == nil || !strings.Contains(err.Error(), "redirected more than") {
		t.Fatalf("err = %v，期望跳数超限", err)
	}
}

// TestDownloadToFileEnforcesMaxBytes：响应体超过上限时报错且不留下半截文件。
func TestDownloadToFileEnforcesMaxBytes(t *testing.T) {
	body := make([]byte, 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "big.bin")

	d := &HTTPDownloader{Client: srv.Client(), MaxBytes: 1024}
	_, _, err := DownloadToFileWithProgress(context.Background(), d, srv.URL+"/big.bin", dest, nil)
	if !errors.Is(err, ErrDownloadTooLarge) {
		t.Fatalf("err = %v，期望 ErrDownloadTooLarge", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("超限后不应留下目标文件: %v", statErr)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("超限后不应留下临时文件: %v", left)
	}

	// 恰好到上限：允许。
	d.MaxBytes = int64(len(body))
	if _, n, err := DownloadToFileWithProgress(context.Background(), d, srv.URL+"/big.bin", dest, nil); err != nil || n != int64(len(body)) {
		t.Fatalf("恰好到上限应通过: n=%d err=%v", n, err)
	}
}

// TestComponentCachePathKeyedBySource 守住“改 URL / 改版本不会命中旧缓存”。
// runc 的 basename 固定是 runc.amd64，版本只在 URL 路径里；只按 basename
// 缓存会把旧二进制静默复用。
func TestComponentCachePathKeyedBySource(t *testing.T) {
	root := filepath.Join(t.TempDir(), "release")
	oldURL := "https://github.com/opencontainers/runc/releases/download/v1.5.1/runc.amd64"
	newURL := "https://github.com/opencontainers/runc/releases/download/v1.5.2/runc.amd64"
	mirrorURL := "https://mirror.example/runc/v1.5.1/runc.amd64"

	oldPath := ComponentCachePath(root, "runc", "v1.5.2", "amd64", oldURL)
	newPath := ComponentCachePath(root, "runc", "v1.5.2", "amd64", newURL)
	mirrorPath := ComponentCachePath(root, "runc", "v1.5.2", "amd64", mirrorURL)

	if oldPath == newPath {
		t.Fatalf("版本变化不应复用同一缓存路径: %s", oldPath)
	}
	if oldPath == mirrorPath {
		t.Fatalf("镜像 URL 变化不应复用同一缓存路径: %s", oldPath)
	}
	if got := ComponentCachePath(root, "runc", "v1.5.2", "amd64", oldURL); got != oldPath {
		t.Fatalf("同一 URL 的缓存路径应稳定: %s != %s", got, oldPath)
	}
	if filepath.Base(oldPath) != "runc.amd64" {
		t.Fatalf("缓存文件名应保留 basename: %s", oldPath)
	}
	if !strings.Contains(oldPath, filepath.Join("runc", "amd64")) {
		t.Fatalf("缓存路径应包含 component/arch: %s", oldPath)
	}
}

// TestComponentCachePathFallsBackToComponent 锁定 basename 不可用时的回退：
// "."、"." 之类的值不能拼进缓存路径。
func TestComponentCachePathFallsBackToComponent(t *testing.T) {
	for _, raw := range []string{"https://example.com", "https://example.com/", "https://example.com/.", "https://example.com/..", "https://example.com?a=b"} {
		p := ComponentCachePath("/cache", "kubelet", "v1", "amd64", raw)
		if filepath.Base(p) != "kubelet" {
			t.Errorf("ComponentCachePath(%q) basename = %q，期望回退为组件名", raw, filepath.Base(p))
		}
		if strings.Contains(p, "..") {
			t.Errorf("ComponentCachePath(%q) 路径含 ..: %s", raw, p)
		}
	}
}

// TestSourceCachePathSharedByURL：共享归档按 URL+版本+架构 定位，不按组件名，
// 保证多个 k8s 组件指向同一个 server tarball 时只缓存/下载一份。
func TestSourceCachePathSharedByURL(t *testing.T) {
	const raw = "https://dl.k8s.io/v1.37.1/kubernetes-server-linux-amd64.tar.gz"
	a := SourceCachePath("/cache", "v1.37.1", "amd64", raw)
	b := SourceCachePath("/cache", "v1.37.1", "amd64", raw)
	if a != b {
		t.Fatalf("同一来源应得到同一路径：%s != %s", a, b)
	}
	if !strings.Contains(filepath.ToSlash(a), "/_sources/amd64/") {
		t.Fatalf("共享来源路径应位于 _sources/<arch> 下：%s", a)
	}
	if got, want := filepath.Base(a), "kubernetes-server-linux-amd64.tar.gz"; got != want {
		t.Fatalf("basename = %q, want %q", got, want)
	}
	if c := SourceCachePath("/cache", "v1.37.2", "amd64", raw); c == a {
		t.Fatal("版本变化必须让共享缓存失效")
	}
	if c := SourceCachePath("/cache", "v1.37.1", "arm64", raw); c == a {
		t.Fatal("架构变化必须让共享缓存失效")
	}
}
