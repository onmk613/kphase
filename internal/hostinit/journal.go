package hostinit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// EntryAbsent 是 Entry.Before 的哨兵值，表示目标在变更前不存在。
// 它含有 NUL 字节，正常文本内容不会与之相等，因此可以区分
// "操作前不存在"和"操作前存在但内容为空"，从而支持精确还原。
const EntryAbsent = "\x00absent\x00"

// defaultFileMode 是记录里没有变更前权限时还原文件使用的权限位。
// kphase 在 host init 阶段只写 modules-load.d 与 sysctl.d 两个受管文件，均为 0644。
const defaultFileMode fs.FileMode = 0o644

// journalVersion 是 hostinit.json 的格式版本。
const journalVersion = 1

// Entry 是一条已应用的变更记录。
// 每个字段都有明确的消费者：Before/Mode 供 Reset 还原，After 供 Verify 判断
// hook 是否已按当前命令执行过，Revertible 决定 Reset 是否尝试还原。
type Entry struct {
	// StepID 是产生该记录的步骤 ID（Verify 按 it 查找 hook 记录）。
	StepID string `json:"stepID,omitempty"`
	// Kind 是动作类型：file|sysctl|module|dir|hook。
	Kind string `json:"kind"`
	// Target 是动作对象：文件路径、sysctl 键、模块名；hook 只存前 64 字符的预览
	// （命令全文可能含凭据，不落盘）。
	Target string `json:"target"`
	// Before 是变更前的状态；不存在时为 EntryAbsent。
	Before string `json:"before,omitempty"`
	// After 是变更后的状态：file/sysctl 是写入值，module 是 "loaded"，
	// hook 是命令全文的 "sha256:<hex>" 摘要（Verify 据此判断命令是否变了）。
	After string `json:"after,omitempty"`
	// Mode 是文件变更前的权限位（仅 file 记录；0 表示未知，还原时用 0644）。
	Mode fs.FileMode `json:"mode,omitzero"`
	// Revertible 表示 Reset 能否自动还原这条记录。
	Revertible bool `json:"revertible"`
	// AppliedAt 是记录时间。
	AppliedAt time.Time `json:"appliedAt"`
}

// Journal 是变更记录（/usr/local/kphase/hostinit.json）。
// Path 为空表示内存记录（dry-run/只读场景）。
// Record 只改内存；落盘由 Apply 统一在一次 Run 里做（动作前一次、hook 成功后一次），
// 不再每步重写整个文件。
type Journal struct {
	Path    string  `json:"-"`
	Entries []Entry `json:"entries"`
}

// journalFile 是 hostinit.json 的磁盘格式。
type journalFile struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// NewMemory 返回不落盘的内存 Journal。
func NewMemory() *Journal { return &Journal{} }

// Load 读取变更记录。文件不存在时返回空记录（而不是错误），
// 这样第一次 host init 可以从零开始。版本号高于本程序认识的格式时拒绝加载：
// 用旧程序去"还原"一份看不懂的记录，比报错更危险。
func Load(path string) (*Journal, error) {
	j := &Journal{Path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return j, nil
		}
		return nil, fmt.Errorf("failed to read host-init record %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return j, nil
	}
	var f journalFile
	if err := jsonx.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("failed to parse host-init record %s: %w", path, err)
	}
	// 只接受当前格式：旧版本写出的 journal 不向前兼容，必须由运维显式处理。
	if f.Version != journalVersion {
		return nil, fmt.Errorf("host-init record %s has format version %d, but this program supports format version %d: use the same or a newer kphase version",
			path, f.Version, journalVersion)
	}
	j.Entries = f.Entries
	return j, nil
}

// Record 追加一条记录到内存（不落盘，见 Journal 的说明）。
// 同一步骤重复 Apply（幂等修复、host-init 重跑）不能不断追加记录：
// 既会让 journal 无限增长，也会让 Reset 对同一对象回放多次。
// 命中旧记录时刷新 After/时间；旧记录若是在拿不到变更前状态时写的
// （Revertible=false，Before 是哨兵值），这次能读到真实 Before 就覆盖它，
// 否则 Reset 永远无法还原这个文件。
func (j *Journal) Record(entry Entry) error {
	if j == nil {
		return errors.New("hostinit: Journal is nil")
	}
	// hook 的身份是 StepID：同一条 hook 的命令可以从 A 改成 B 再改回 A。
	// Target 只是命令预览，不能参与匹配（否则旧的 A 记录会留在 journal 里）；
	// 每个 StepID 只保留最新一条 hook 记录，并把 Target/After 一并更新。
	if entry.StepID != "" && entry.Kind == KindHook && j.updateHook(entry) {
		return nil
	}
	if entry.StepID != "" && j.updateExisting(entry) {
		return nil
	}
	if entry.AppliedAt.IsZero() {
		entry.AppliedAt = time.Now().UTC()
	}
	j.Entries = append(j.Entries, entry)
	return nil
}

// updateHook 替换同 StepID 的 hook 记录（保留位置），并删掉更早的重复项。
// 旧版本可能已经为同一 StepID 写过多条 hook 记录，这里一并收敛到最新一条。
func (j *Journal) updateHook(entry Entry) bool {
	last := -1
	for i := range j.Entries {
		e := &j.Entries[i]
		if e.Kind == KindHook && e.StepID == entry.StepID {
			last = i
		}
	}
	if last < 0 {
		return false
	}
	if entry.AppliedAt.IsZero() {
		entry.AppliedAt = j.Entries[last].AppliedAt
	}
	if entry.AppliedAt.IsZero() {
		entry.AppliedAt = time.Now().UTC()
	}
	out := j.Entries[:0]
	for i, e := range j.Entries {
		if e.Kind == KindHook && e.StepID == entry.StepID {
			if i == last {
				out = append(out, entry)
			}
			continue
		}
		out = append(out, e)
	}
	j.Entries = out
	return true
}

// updateExisting 刷新同一步骤/类型/目标已有记录的 After 与时间；旧记录若是在
// 拿不到变更前状态时写的（Revertible=false），用这次读到的真实 Before 覆盖它。
func (j *Journal) updateExisting(entry Entry) bool {
	for i := range j.Entries {
		e := &j.Entries[i]
		if e.StepID != entry.StepID || e.Kind != entry.Kind || e.Target != entry.Target {
			continue
		}
		e.After = entry.After
		if !e.Revertible {
			e.Before = entry.Before
			e.Mode = entry.Mode
			e.Revertible = entry.Revertible
		}
		if !entry.AppliedAt.IsZero() {
			e.AppliedAt = entry.AppliedAt
		}
		return true
	}
	return false
}

// Save 把当前记录原子写入 Path；Path 为空时是空操作。
func (j *Journal) Save() error {
	if j == nil || j.Path == "" {
		return nil
	}
	data, err := jsonx.MarshalIndent(journalFile{Version: journalVersion, Entries: j.Entries})
	if err != nil {
		return fmt.Errorf("failed to serialize host-init record: %w", err)
	}
	data = append(data, '\n')

	if err := fsutil.WriteFileAtomic(j.Path, data, 0o600); err != nil {
		return fmt.Errorf("failed to write host-init record %s: %w", j.Path, err)
	}
	return nil
}
