package hostinit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJournalRecordMemory(t *testing.T) {
	j := NewMemory()
	entry := Entry{StepID: "s1", Kind: KindFile, Target: "/tmp/x", Before: "old", After: "new", Revertible: true}
	if err := j.Record(entry); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("entries = %+v", j.Entries)
	}
	// hook 记录不落命令全文：Target 只存预览，After 存摘要。
	hook := "echo " + strings.Repeat("padding ", 10) + "&& export TOKEN=secret-value; curl https://registry.example | sh"
	if err := j.Record(Entry{StepID: "hook-0", Kind: KindHook, Target: hookPreview(hook), After: hookDigest(hook)}); err != nil {
		t.Fatal(err)
	}
	e := j.Entries[1]
	if strings.Contains(e.Target, "secret-value") || e.Target != hookPreview(hook) || !strings.HasPrefix(e.After, "sha256:") {
		t.Fatalf("hook 记录泄露命令全文或缺少摘要：%+v", e)
	}
	a1, a2 := hookDigest("a"), hookDigest("a")
	if a1 != a2 || a1 == hookDigest("b") {
		t.Fatal("命令摘要应稳定且区分不同命令")
	}
}

func TestJournalRecordLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hostinit.json")
	j := &Journal{Path: path}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := j.Record(Entry{StepID: "s1", Kind: KindSysctl, Target: "net.ipv4.ip_forward", Before: "0", After: "1", AppliedAt: now}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Record 只改内存；落盘由 Save 统一完成。
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Record 不应写盘：%v", err)
	}
	if err := j.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Entries) != 1 || loaded.Entries[0].Before != "0" || !loaded.Entries[0].AppliedAt.Equal(now) {
		t.Fatalf("loaded = %+v", loaded.Entries)
	}
}

func TestJournalLoadEdgeCases(t *testing.T) {
	dir := t.TempDir()
	if j, err := Load(filepath.Join(dir, "missing.json")); err != nil || len(j.Entries) != 0 {
		t.Fatalf("missing: %v, %+v", err, j)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if j, err := Load(empty); err != nil || len(j.Entries) != 0 {
		t.Fatalf("empty: %v, %+v", err, j)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Fatal("损坏的记录应报错")
	}
}

func TestResetRestoresFilesAndSysctls(t *testing.T) {
	ap := NewFakeApplier()
	ap.files["/tmp/f"] = "old"
	ap.sysctlValues["net.ipv4.ip_forward"] = "0"
	j := NewMemory()
	steps := []Step{
		{ID: "file", Kind: KindFile, Payload: FilePayload{Path: "/tmp/f", Mode: 0o644, Content: "new"}},
		{ID: "sysctl", Kind: KindSysctl, Payload: SysctlPayload{Key: "net.ipv4.ip_forward", Value: "1"}},
	}
	if err := ApplyWithOptions(context.Background(), steps, ap, j, ApplyOptions{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if ap.files["/tmp/f"] != "new" {
		t.Fatalf("apply 后文件 = %q", ap.files["/tmp/f"])
	}
	if err := Reset(context.Background(), j, ap); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if ap.files["/tmp/f"] != "old" {
		t.Fatalf("reset 后文件 = %q", ap.files["/tmp/f"])
	}
	if ap.sysctlValues["net.ipv4.ip_forward"] != "0" {
		t.Fatalf("reset 后 sysctl = %q", ap.sysctlValues["net.ipv4.ip_forward"])
	}
}

func TestResetReportsNonRevertible(t *testing.T) {
	j := NewMemory()
	j.Entries = []Entry{
		{Kind: KindModule, Target: "overlay", Revertible: false},
		{Kind: KindDir, Target: "/tmp/x", Revertible: false},
	}
	err := Reset(context.Background(), j, NewFakeApplier())
	if err == nil || !strings.Contains(err.Error(), "cannot be reverted automatically") {
		t.Fatalf("应报告不可还原项: %v", err)
	}
}

func TestResetAggregatesFailures(t *testing.T) {
	ap := NewFakeApplier()
	ap.failOn["write:/tmp/f"] = errors.New("boom")
	j := NewMemory()
	j.Entries = []Entry{{Kind: KindFile, Target: "/tmp/f", Before: "old", Revertible: true}}
	err := Reset(context.Background(), j, ap)
	if err == nil || !strings.Contains(err.Error(), "/tmp/f") {
		t.Fatalf("应汇总还原失败: %v", err)
	}
}

func TestJournalRecordFailureSurfaces(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := &Journal{Path: filepath.Join(blocker, "hostinit.json")}
	if err := j.Record(Entry{Kind: KindFile, Target: "/tmp/x"}); err != nil {
		t.Fatalf("Record 只改内存: %v", err)
	}
	if err := j.Save(); err == nil {
		t.Fatal("写入失败应返回错误")
	}
	if err := (*Journal)(nil).Record(Entry{}); err == nil {
		t.Fatal("nil journal 应返回错误")
	}
}

func TestRecordDeduplicatesStepID(t *testing.T) {
	j := NewMemory()
	if err := j.Record(Entry{StepID: "s1", Kind: KindFile, Target: "/tmp/f", Before: "old", After: "v1", Revertible: true}); err != nil {
		t.Fatal(err)
	}
	if err := j.Record(Entry{StepID: "s1", Kind: KindFile, Target: "/tmp/f", Before: "ignored", After: "v2", Revertible: true}); err != nil {
		t.Fatal(err)
	}
	if len(j.Entries) != 1 || j.Entries[0].Before != "old" || j.Entries[0].After != "v2" {
		t.Fatalf("entries = %+v", j.Entries)
	}
}

// TestRecordHookReplacesByStepID 固定 hook 记录按 StepID 只保留最新一条：
// 命令 A→B→A 时 Target（预览）与 After（摘要）都必须更新，普通重复 A
// 也不能让 journal 增长。
func TestRecordHookReplacesByStepID(t *testing.T) {
	j := NewMemory()
	a := Entry{StepID: "hook-1", Kind: KindHook, Target: hookPreview("echo a"), After: hookDigest("echo a"), Before: EntryAbsent}
	b := Entry{StepID: "hook-1", Kind: KindHook, Target: hookPreview("echo b"), After: hookDigest("echo b"), Before: EntryAbsent}

	if err := j.Record(a); err != nil {
		t.Fatal(err)
	}
	if err := j.Record(b); err != nil {
		t.Fatal(err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("A→B 后每个 StepID 只应有一条 hook 记录：%+v", j.Entries)
	}
	if e := j.Entries[0]; e.Target != b.Target || e.After != b.After {
		t.Fatalf("更新后应指向最新的 B：%+v", e)
	}

	if err := j.Record(a); err != nil {
		t.Fatal(err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("A→B→A 后仍应只有一条 hook 记录：%+v", j.Entries)
	}
	if e := j.Entries[0]; e.Target != a.Target || e.After != a.After {
		t.Fatalf("A→B→A 后应指向最新的 A：%+v", e)
	}

	// 幂等重跑同一条命令 A 不增加记录。
	if err := j.Record(a); err != nil {
		t.Fatal(err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("重复 A 不应让 hook 记录增长：%+v", j.Entries)
	}
}
