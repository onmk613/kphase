package artifact

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

func validMeta(t *testing.T) *Meta {
	t.Helper()
	body := "kubelet"
	return &Meta{
		FormatVersion: FormatVersion,
		Release:       bom.MustLoad().Release,
		Kubernetes:    bom.MustLoad().Kubernetes,
		Arch:          "amd64",
		OS:            "linux",
		Created:       time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC),
		Builder:       "test",
		Files: []FileEntry{
			{
				Path: "bin/k8s/kubelet", SHA256: fsutil.SHA256Bytes([]byte(body)),
				Size: int64(len(body)), Mode: "0755", Component: "kubelet", Category: "k8s",
			},
		},
	}
}

func TestMetaRoundTrip(t *testing.T) {
	m := validMeta(t)
	raw, err := MarshalMeta(m)
	if err != nil {
		t.Fatalf("MarshalMeta: %v", err)
	}
	got, err := ParseMeta(raw)
	if err != nil {
		t.Fatalf("ParseMeta: %v", err)
	}
	if got.Release != m.Release || len(got.Files) != 1 || got.Files[0].Path != "bin/k8s/kubelet" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if got.FormatVersion != FormatVersion {
		t.Fatalf("formatVersion = %d", got.FormatVersion)
	}
}

func TestMetaRejectsOldFormat(t *testing.T) {
	m := validMeta(t)
	m.FormatVersion = 1
	if err := m.Validate(); err == nil {
		t.Fatal("formatVersion 1 must be rejected")
	}
}

func TestMetaRejectsReservedAndTraversal(t *testing.T) {
	cases := []string{"meta.json", ".complete", "../escape", "/abs", "bin/../x", "bin//x"}
	for _, p := range cases {
		m := validMeta(t)
		m.Files[0].Path = p
		if err := m.Validate(); err == nil {
			t.Errorf("path %q must be rejected", p)
		}
	}
}

func TestMetaRejectsBadDigest(t *testing.T) {
	m := validMeta(t)
	m.Files[0].SHA256 = "sha256:xyz"
	if err := m.Validate(); err == nil {
		t.Fatal("invalid sha256 must be rejected")
	}
}

// TestFileModeIsStrict 锁定权限字符串的严格解析：只接受 3–4 位八进制且 ≤ 0777。
// 以前 Sscanf("%o") 会接受 "0o755"、"755xyz" 这类脏值。
func TestFileModeIsStrict(t *testing.T) {
	good := map[string]fs.FileMode{"": 0o644, "644": 0o644, "0755": 0o755, "755": 0o755, "0777": 0o777, "0644": 0o644}
	for in, want := range good {
		mode, err := FileEntry{Path: "x", Mode: in}.FileMode()
		if err != nil || mode != want {
			t.Errorf("FileMode(%q) = %v, %v；期望 %o", in, mode, err, want)
		}
	}
	for _, bad := range []string{"0o755", "755xyz", "0755 ", " 755", "07", "7", "00644", "01000", "1777", "4755", "+755", "-644", "0x1ff", "abc", "8"} {
		if _, err := (FileEntry{Path: "x", Mode: bad}).FileMode(); err == nil {
			t.Errorf("FileMode(%q) 应被拒绝", bad)
		}
	}
	// Validate 与 FileMode 共用同一份规则。
	m := validMeta(t)
	m.Files[0].Mode = "0o755"
	if err := m.Validate(); err == nil {
		t.Fatal("Validate 必须拒绝非法 mode")
	}
}

// TestParseMetaIsStrict：未知字段与尾随内容都拒绝。
func TestParseMetaIsStrict(t *testing.T) {
	raw, err := MarshalMeta(validMeta(t))
	if err != nil {
		t.Fatal(err)
	}
	// 未知字段。
	tampered := bytes.Replace(raw, []byte(`"release"`), []byte(`"unexpected": 1, "release"`), 1)
	if _, err := ParseMeta(tampered); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("未知字段必须拒绝，err=%v", err)
	}
	// 尾随第二个 JSON 值。
	if _, err := ParseMeta(append(append([]byte{}, raw...), []byte(`{"release":"x"}`)...)); err == nil {
		t.Fatal("尾随多余内容必须拒绝")
	}
	// 合法输入仍然通过，且索引可用。
	m, err := ParseMeta(raw)
	if err != nil {
		t.Fatalf("ParseMeta: %v", err)
	}
	if _, ok := m.Find("bin/k8s/kubelet"); !ok {
		t.Fatal("Find 应命中")
	}
	if _, ok := m.Find("nope"); ok {
		t.Fatal("Find 不应命中不存在的路径")
	}
	// 直接构造的 Meta 也能懒建索引。
	direct := &Meta{Files: []FileEntry{{Path: "a"}, {Path: "b"}}}
	if f, ok := direct.Find("b"); !ok || f.Path != "b" {
		t.Fatal("直接构造的 Meta 应能 Find")
	}
	// Normalize 后索引失效并重建。
	direct.Files = []FileEntry{{Path: "c"}}
	direct.Normalize()
	if _, ok := direct.Find("a"); ok {
		t.Fatal("Normalize 后旧路径不应再命中")
	}
	if _, ok := direct.Find("c"); !ok {
		t.Fatal("Normalize 后新路径应命中")
	}
}

func TestMetaNormalize(t *testing.T) {
	m := validMeta(t)
	m.Files = append(m.Files, m.Files[0])
	m.Files = append(m.Files, FileEntry{Path: "bin/k8s/aaa", Mode: "0644"})
	m.Images = []ImageEntry{{Reference: "z"}, {Reference: "a"}}
	m.Components = []ComponentEntry{{Name: "z"}, {Name: "a"}}
	m.Normalize()
	if len(m.Files) != 2 {
		t.Fatalf("files = %d, want 2", len(m.Files))
	}
	if m.Files[0].Path != "bin/k8s/aaa" {
		t.Fatalf("files not sorted: %+v", m.Files)
	}
	if m.Images[0].Reference != "a" || m.Components[0].Name != "a" {
		t.Fatalf("images/components not sorted")
	}
}

func TestPlatformCheck(t *testing.T) {
	m := validMeta(t)
	if err := m.CheckPlatform("linux", "amd64"); err != nil {
		t.Fatalf("CheckPlatform: %v", err)
	}
	if err := m.CheckPlatform("darwin", "amd64"); err == nil {
		t.Fatal("OS mismatch must fail")
	}
	if err := m.CheckPlatform("linux", "arm64"); err == nil {
		t.Fatal("arch mismatch must fail")
	}
}
