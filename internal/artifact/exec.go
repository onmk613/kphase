package artifact

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// ExecInfo 是从可执行文件头部读出的平台信息。
type ExecInfo struct {
	// Format 为空表示不是可识别的可执行文件。
	Format string
	// OS 为空表示无法判断。
	OS string
	// Arch 为空表示无法判断。
	Arch string
}

const elfMagic = "\x7fELF"

// 只登记 kphase 支持的架构（BOM 的 arch 列表只有 amd64/arm64）。
// 其它 machine 不猜：CheckExecutable 对"识别不出架构"的文件按不匹配处理。
var (
	elfMachines = map[uint16]string{
		62:  "amd64",
		183: "arm64",
	}
	machoCPUs = map[uint32]string{
		0x01000007: "amd64",
		0x0100000c: "arm64",
	}
)

// sniffExecutable 只读头部，判断可执行文件的格式与目标平台。
func sniffExecutable(r io.ReaderAt) ExecInfo {
	buf := make([]byte, 64)
	n, err := r.ReadAt(buf, 0)
	if err != nil && n < 4 {
		return ExecInfo{}
	}
	buf = buf[:n]
	switch {
	case len(buf) >= 4 && string(buf[:4]) == elfMagic:
		return elfHeader(buf)
	case len(buf) >= 8 && (binary.LittleEndian.Uint32(buf) == 0xfeedfacf || binary.LittleEndian.Uint32(buf) == 0xfeedface):
		return machoHeader(buf)
	case len(buf) >= 4 && binary.BigEndian.Uint32(buf) == 0xcafebabe:
		return ExecInfo{Format: "Mach-O universal binary", OS: "darwin"}
	case len(buf) >= 2 && buf[0] == 'M' && buf[1] == 'Z':
		return ExecInfo{Format: "PE", OS: "windows"}
	default:
		return ExecInfo{}
	}
}

// CheckExecutable 校验 path 是不是目标 OS/架构的可执行文件。
// 只读文件头，不执行它。
// 要求能识别出架构且与 arch 一致：识别不出（例如 386/riscv64 或 PE）视为不匹配，
// 而不是"格式对就放行"——物料里混进其它架构的二进制必须在打包阶段被拦住。
func CheckExecutable(p, osName, arch string) error {
	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("failed to open executable %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	return checkExecutableInfo(sniffExecutable(f), p, osName, arch)
}

// checkExecutableInfo 把 sniffExecutable 读到的头部按与 CheckExecutable
// 相同的规则判定。VerifyArchive 不能在磁盘上临时解包，因此直接对归档流
// 的前 64 字节调用它。
func checkExecutableInfo(h ExecInfo, p, osName, arch string) error {
	if h.Format == "" {
		return fmt.Errorf("%s is not a recognized executable (ELF/Mach-O/PE)", p)
	}
	if h.OS != "" && osName != "" && h.OS != osName {
		return fmt.Errorf("%s is a %s executable, but the target OS is %s", p, h.OS, osName)
	}
	if arch != "" && h.Arch == "" {
		return fmt.Errorf("%s is a %s executable, but its architecture cannot be determined (target platform is %s/%s)", p, h.OS, osName, arch)
	}
	if h.Arch != "" && arch != "" && h.Arch != arch {
		return fmt.Errorf("%s is a %s/%s executable, but the target platform is %s/%s", p, h.OS, h.Arch, osName, arch)
	}
	return nil
}

func elfHeader(buf []byte) ExecInfo {
	h := ExecInfo{Format: "ELF", OS: "linux"}
	if len(buf) < 20 {
		return h
	}
	var machine uint16
	if buf[5] == 2 { // EI_DATA = ELFDATA2MSB
		machine = binary.BigEndian.Uint16(buf[18:20])
	} else {
		machine = binary.LittleEndian.Uint16(buf[18:20])
	}
	if arch, ok := elfMachines[machine]; ok {
		h.Arch = arch
	}
	return h
}

func machoHeader(buf []byte) ExecInfo {
	h := ExecInfo{Format: "Mach-O", OS: "darwin"}
	if len(buf) < 8 {
		return h
	}
	if arch, ok := machoCPUs[binary.LittleEndian.Uint32(buf[4:8])]; ok {
		h.Arch = arch
	}
	return h
}
