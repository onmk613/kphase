package hostinit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/util/fsutil"
)

// TestCorruptJournalIsPreserved 守住 reset 的可还原性：hostinit.json 损坏时
// 不能被"当成没有记录"再整份覆盖，否则 /etc/hosts、sysctl、时区等 Before 值
// 永久丢失，`kphase reset` 之后再也回不到原状。改名备份只在 Run 的写入前发生；
// Check/journal() 必须只读。
func TestCorruptJournalIsPreserved(t *testing.T) {
	pc := testContext(t)
	path := pc.Paths.HostInitRecord()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const corrupt = "{ this is not a valid journal"
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}

	// Check 路径：只读，不改名、不写入。
	got := (&Phase{}).journal(pc)
	if got == nil || len(got.Entries) != 0 || got.Path != path {
		t.Fatalf("损坏记录应重建成指向同一路径的空 journal：%+v", got)
	}
	done, err := (&Phase{Applier: newFakeApplier()}).Check(context.Background(), pc)
	if err != nil || done {
		t.Fatalf("损坏记录时 Check 应为 (false, nil)，得到 (%v, %v)", done, err)
	}
	if data, _ := os.ReadFile(path); string(data) != corrupt {
		t.Fatalf("Check/journal() 不得改动损坏文件：%q", data)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("Check 不应生成备份文件：%v", entries)
	}

	// Run 路径：写入前改名备份，再用注入的时钟生成文件名。
	pc.Now = func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC) }
	ap := newFakeApplier()
	if err := (&Phase{Applier: ap}).Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Run 后应重建记录: %v", err)
	}
	backup := path + ".corrupt-" + fsutil.Timestamp(pc.Clock())
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatalf("损坏的 hostinit.json 必须在 Run 写入前改名备份: %v", err)
	}
	if string(data) != corrupt {
		t.Fatalf("备份内容被改写：%q", data)
	}
}
