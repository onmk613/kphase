package artifact

import (
	"os"
	"runtime"
	"testing"
)

func TestCheckExecutable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip("os.Executable:", err)
	}
	if err := CheckExecutable(exe, runtime.GOOS, runtime.GOARCH); err != nil {
		t.Fatalf("CheckExecutable(%s/%s): %v", runtime.GOOS, runtime.GOARCH, err)
	}
	other := "amd64"
	if runtime.GOARCH == "amd64" {
		other = "arm64"
	}
	if err := CheckExecutable(exe, runtime.GOOS, other); err == nil {
		t.Fatalf("arch mismatch should fail（%s vs %s）", runtime.GOARCH, other)
	}
}

func TestSniffExecutableRejectsText(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "text-*")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("#!/bin/sh\necho hi\n")
	_ = f.Close()
	info, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = info.Close() }()
	if got := sniffExecutable(info); got.Format != "" {
		t.Fatalf("text file detected as %+v", got)
	}
}

// fakeELF 生成一个只带文件头的 ELF，machine 决定架构（62=amd64，183=arm64，3=386）。
func fakeELF(machine uint16) []byte {
	b := make([]byte, 64)
	copy(b, elfMagic)
	b[4] = 2                   // ELFCLASS64
	b[5] = 1                   // ELFDATA2LSB
	b[18] = byte(machine)      // e_machine 低字节（小端）
	b[19] = byte(machine >> 8) // e_machine 高字节
	return b
}

// TestCheckExecutableRejectsUnknownArch 守住"识别不出架构就不放行"：
// 386 的 ELF 不能因为"格式对"被当成 amd64。
func TestCheckExecutableRejectsUnknownArch(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, machine uint16) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, fakeELF(machine), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := CheckExecutable(write("amd64", 62), "linux", "amd64"); err != nil {
		t.Fatalf("amd64 ELF 应通过: %v", err)
	}
	if err := CheckExecutable(write("arm64", 183), "linux", "arm64"); err != nil {
		t.Fatalf("arm64 ELF 应通过: %v", err)
	}
	if err := CheckExecutable(dir+"/arm64", "linux", "amd64"); err == nil {
		t.Fatal("架构不一致必须报错")
	}
	if err := CheckExecutable(write("386", 3), "linux", "amd64"); err == nil {
		t.Fatal("无法识别架构的 ELF 不能放行")
	}
	if err := CheckExecutable(dir+"/386", "linux", ""); err != nil {
		t.Fatalf("不指定目标架构时只校验格式: %v", err)
	}
}
