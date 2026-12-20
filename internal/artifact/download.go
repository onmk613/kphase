package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Downloader 拉取一个 URL。所有网络访问都必须经过这个接口，内存/本地
// 文件的实现覆盖，真实实现是 HTTPDownloader。
type Downloader interface {
	// Download 返回 url 的响应体，由调用方负责关闭。
	Download(ctx context.Context, url string) (io.ReadCloser, error)
}

// DefaultDownloadTimeout 限制单次下载的时长。
const DefaultDownloadTimeout = 15 * time.Minute

// downloadHeaderTimeout 限制等待响应头的时间。
const downloadHeaderTimeout = 60 * time.Second

// DefaultMaxDownloadBytes 是单个组件下载的大小上限（4 GiB）。
// 没有上限时，被篡改/配错的 source 可以用无限响应把磁盘或内存写满；
// kphase 的组件（最大的 containerd/cni 归档）远小于这个数。
const DefaultMaxDownloadBytes int64 = 4 << 30

// maxRedirects 是允许的重定向跳数（标准库默认 10 跳，这里收紧）。
const maxRedirects = 5

// HTTPDownloader 是生产环境的 Downloader。
// 行为约定：
//   - 只接受 https；http 仅在目标是回环地址（127.0.0.1/localhost/::1）或显式
//     AllowInsecure 时放行。组件 URL 来自可替换的 BOM，明文下载等于把二进制
//     的完整性交给链路上的任何一跳；
//   - 不发送 If-None-Match/If-Modified-Since：本地缓存的新鲜度由文件是否存在决定；
//   - 非 200 一律报错；重定向最多 maxRedirects 跳，且拒绝 https→http 降级、
//     重定向目标同样要通过协议检查（回环 http 不能跳到公网 http）；
//   - 下载字节数受 MaxBytes 限制（见 DownloadToFile）。
type HTTPDownloader struct {
	// Client 是 HTTP 客户端；为 nil 时使用带 DefaultDownloadTimeout 的客户端。
	// 自定义 Client 的 CheckRedirect 会在本包的重定向策略之后被调用。
	Client *http.Client
	// AllowInsecure 允许任意 http 地址（CLI 的 --allow-insecure-download）。
	AllowInsecure bool
	// MaxBytes 限制单次下载的大小；<= 0 表示 DefaultMaxDownloadBytes。
	MaxBytes int64
}

// NewHTTPDownloader 返回带合理超时的下载器。
func NewHTTPDownloader() *HTTPDownloader {
	return &HTTPDownloader{Client: defaultHTTPClient()}
}

func defaultHTTPClient() *http.Client {
	// http.DefaultTransport 的类型是实现细节；不是 *http.Transport 时退回
	// 共享的默认 Transport（不能 Clone 就不 Clone）。
	transport := http.DefaultTransport
	if t, ok := transport.(*http.Transport); ok {
		t = t.Clone()
		t.ResponseHeaderTimeout = downloadHeaderTimeout
		t.Proxy = http.ProxyFromEnvironment
		transport = t
	}
	return &http.Client{
		Timeout:   DefaultDownloadTimeout,
		Transport: transport,
	}
}

func (d *HTTPDownloader) client() *http.Client {
	if d != nil && d.Client != nil {
		return d.Client
	}
	return defaultHTTPClient()
}

// insecureAllowed 报告该下载器是否放行任意 http。
func (d *HTTPDownloader) insecureAllowed() bool {
	return d != nil && d.AllowInsecure
}

// isLoopbackHost 报告 host 是否是回环地址（含 127.0.0.0/8、::1 与 localhost）。
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// checkURL 校验一个 URL 的协议策略；allowInsecure 为 true 时放行 http。
func checkURL(u *url.URL, allowInsecure bool) error {
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowInsecure || isLoopbackHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf(
			"download URL %q uses plaintext http; only https is allowed (http is limited to loopback addresses). Configure TLS for internal mirrors, or add --allow-insecure-download after confirming the risk",
			redactURL(u))
	default:
		return fmt.Errorf("download URL %q has unsupported scheme %q (only https is supported)", redactURL(u), u.Scheme)
	}
}

// redactURL 渲染 URL 用于错误信息，去掉可能的 userinfo 密码。
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	if c.User != nil {
		if _, has := c.User.Password(); has {
			c.User = url.UserPassword(c.User.Username(), "***")
		}
	}
	return c.String()
}

// withRedirectPolicy 返回一个带重定向策略的客户端副本。
// 策略顺序：跳数上限 → 禁止 https→http 降级 → 目标协议检查 → 调用方原有 CheckRedirect。
func withRedirectPolicy(c *http.Client, allowInsecure bool) *http.Client {
	out := *c
	next := c.CheckRedirect
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("download redirected more than %d times (starting at %s)", maxRedirects, redactURL(via[0].URL))
		}
		if prev := via[len(via)-1]; prev.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("refusing https→%s redirect downgrade: %s → %s", req.URL.Scheme, redactURL(prev.URL), redactURL(req.URL))
		}
		if err := checkURL(req.URL, allowInsecure); err != nil {
			return err
		}
		if next != nil {
			return next(req, via)
		}
		return nil
	}
	return &out
}

// Download 实现 Downloader。
func (d *HTTPDownloader) Download(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	rc, _, err := d.DownloadWithLength(ctx, rawURL)
	return rc, err
}

// DownloadWithLength 实现带 Content-Length 的下载。响应没有合法的
// Content-Length（chunked/压缩后已解码）时返回 -1。
func (d *HTTPDownloader) DownloadWithLength(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, -1, err
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, -1, fmt.Errorf("artifact: invalid download URL %q: %w", rawURL, err)
	}
	if err := checkURL(u, d.insecureAllowed()); err != nil {
		return nil, -1, fmt.Errorf("artifact: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, -1, fmt.Errorf("artifact: failed to build download request: %w", err)
	}
	ua := "kphase"
	if b, err := bom.Load(); err == nil {
		ua += "/" + b.Release
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "*/*")
	resp, err := withRedirectPolicy(d.client(), d.insecureAllowed()).Do(req)
	if err != nil {
		return nil, -1, fmt.Errorf("artifact: failed to download %s (network unreachable, timed out, or redirect rejected by policy): %w", redactURL(u), err)
	}
	if resp.StatusCode != http.StatusOK {
		status := resp.Status
		if status == "" {
			status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		}
		_ = resp.Body.Close()
		return nil, -1, fmt.Errorf("artifact: download of %s returned HTTP %s (expected 200)", redactURL(u), status)
	}
	return resp.Body, resp.ContentLength, nil
}

// maxBytes 返回单次下载的上限。
func (d *HTTPDownloader) maxBytes() int64 {
	if d != nil && d.MaxBytes > 0 {
		return d.MaxBytes
	}
	return DefaultMaxDownloadBytes
}

// ErrDownloadTooLarge 在响应体超过上限时返回（DownloadToFile 会包装它）。
var ErrDownloadTooLarge = errors.New("artifact: download exceeds the size limit")

// DownloadProgress 是长下载期间的一次进度快照。
// Total 为 -1 表示服务器没有给出可信的 Content-Length。
type DownloadProgress struct {
	Completed int64
	Total     int64
	Elapsed   time.Duration
}

// DownloadProgressFunc 接收节流后的下载进度（最终回调保证在调用返回前发生）。
type DownloadProgressFunc func(DownloadProgress)

// sizedDownloader 是可选的 Downloader 扩展；不实现它的下载器也能工作，
// 只是 Total 未知。
type sizedDownloader interface {
	DownloadWithLength(ctx context.Context, rawURL string) (io.ReadCloser, int64, error)
}

const downloadProgressInterval = time.Second

type downloadProgressReader struct {
	r         io.Reader
	on        DownloadProgressFunc
	total     int64
	completed int64
	started   time.Time
	last      time.Time
}

func (r *downloadProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.completed += int64(n)
	if r.on != nil && time.Since(r.last) >= downloadProgressInterval {
		now := time.Now()
		r.last = now
		r.on(DownloadProgress{Completed: r.completed, Total: r.total, Elapsed: now.Sub(r.started)})
	}
	return n, err
}

// DownloadToFile 把 url 下载到 dest，返回 "sha256:<hex>" 与字节数。
// 先写临时文件再原子改名；失败时不会留下半截文件。
// 最多读取 maxBytes(d)+1 字节：多读的那一字节用来区分"恰好到上限"与"超限"。
func DownloadToFile(ctx context.Context, d Downloader, rawURL, dest string) (string, int64, error) {
	return DownloadToFileWithProgress(ctx, d, rawURL, dest, nil)
}

// DownloadToFileWithProgress 与 DownloadToFile 相同，并在下载过程中以约一秒
// 的间隔回调 onProgress，结束（含失败）时再回调一次最终值。
func DownloadToFileWithProgress(ctx context.Context, d Downloader, rawURL, dest string, onProgress DownloadProgressFunc) (string, int64, error) {
	if d == nil {
		return "", 0, fmt.Errorf("artifact: no Downloader configured; cannot download %s", rawURL)
	}
	if strings.TrimSpace(dest) == "" {
		return "", 0, fmt.Errorf("artifact: download destination path is empty")
	}
	rc, total, err := openDownload(ctx, d, rawURL)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = rc.Close() }()
	limit := maxBytesOf(d)
	// 摘要与落盘同步进行：字节同时喂给哈希与临时文件，写完即可算出 sha256，
	// 不需要下载完再读一遍盘。LimitReader 保证磁盘上最多只落 limit+1 字节。
	h := sha256.New()
	var n int64
	started := time.Now()
	if onProgress != nil {
		onProgress(DownloadProgress{Completed: 0, Total: total, Elapsed: 0})
		defer func() {
			onProgress(DownloadProgress{Completed: n, Total: total, Elapsed: time.Since(started)})
		}()
	}
	reader := &downloadProgressReader{
		r:       io.LimitReader(rc, limit+1),
		on:      onProgress,
		total:   total,
		started: started,
		last:    started,
	}
	if err := fsutil.WriteStreamingAtomic(dest, 0o644, func(w io.Writer) error {
		var err error
		n, err = io.Copy(io.MultiWriter(w, h), reader)
		if err != nil {
			return fmt.Errorf("artifact: failed to download %s: %w", rawURL, err)
		}
		if n > limit {
			return fmt.Errorf("%w (%s, limit %d bytes)", ErrDownloadTooLarge, rawURL, limit)
		}
		return nil
	}); err != nil {
		return "", 0, err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), n, nil
}

// openDownload 在 Downloader 支持时取响应总长度，否则退回普通 Download。
func openDownload(ctx context.Context, d Downloader, rawURL string) (io.ReadCloser, int64, error) {
	if sized, ok := d.(sizedDownloader); ok {
		return sized.DownloadWithLength(ctx, rawURL)
	}
	rc, err := d.Download(ctx, rawURL)
	return rc, -1, err
}

// maxBytesOf 解析 Downloader 的大小上限：HTTPDownloader 用自己的 MaxBytes，
// 其它实现用默认值。
func maxBytesOf(d Downloader) int64 {
	if h, ok := d.(*HTTPDownloader); ok {
		return h.maxBytes()
	}
	return DefaultMaxDownloadBytes
}

// ComponentCachePath 返回组件归档的缓存路径。
// cacheDir 是已经按 release 隔离的缓存目录；布局为
// <cacheDir>/<component>/<arch>/<source-hash>/<URL 的最后一个路径段>。
//
// 按组件 + 架构分目录，避免 kubelet 这类文件名不含架构的下载互相覆盖；
// key 同时包含展开后的完整 URL 与组件版本：镜像站常用不含 {version} 的稳定
// URL（例如 .../containerd-linux-amd64.tar.gz），只 hash URL 会在版本覆盖后
// 静默复用旧二进制。
func ComponentCachePath(cacheDir, component, version, arch, rawURL string) string {
	base := ""
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		base = path.Base(u.Path)
	}
	// 没有可用文件名（空路径、根路径、"."、".."）时回退为组件名：
	// 这些值拼进路径会指向缓存目录本身或它的上一级。
	if base == "" || base == "." || base == ".." || base == "/" {
		base = component
	}
	if arch == "" {
		arch = "unknown"
	}
	sum := sha256.Sum256([]byte(rawURL + "\x00" + version))
	source := hex.EncodeToString(sum[:])[:12]
	return filepath.Join(cacheDir, component, arch, source, base)
}

// SourceCachePath 返回被多个组件共享的归档来源的缓存路径。
// 布局：<cacheDir>/_sources/<arch>/<URL+version+arch 的 sha256 前 12 位>/<URL basename>。
//
// 与 ComponentCachePath 分开：单个二进制仍按组件隔离；像
// kubernetes-server-linux-amd64.tar.gz 这种一份归档提供多个组件的来源，如果按组件
// 缓存会在 bundle pack 时把同一个几百 MB 的包下载多次。_sources 是缓存保留目录，
// BOM 组件名不应使用它。
func SourceCachePath(cacheDir, version, arch, rawURL string) string {
	base := ""
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		base = path.Base(u.Path)
	}
	if base == "" || base == "." || base == ".." || base == "/" {
		base = "source"
	}
	if arch == "" {
		arch = "unknown"
	}
	sum := sha256.Sum256([]byte(rawURL + "\x00" + version + "\x00" + arch))
	source := hex.EncodeToString(sum[:])[:12]
	return filepath.Join(cacheDir, "_sources", arch, source, base)
}
