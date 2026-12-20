package artifact

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ValidateBundlePath 拒绝绝不应出现在物料内的路径。
// 拒绝：空路径、绝对路径、Windows 盘符路径、反斜杠、NUL、任何 ".." 段，
// 以及非规范的 "./x" 形式。清单与 tar 成员都用它校验，是防目录穿越的第一道闸门。
func ValidateBundlePath(p string) error {
	if p == "" {
		return fmt.Errorf("empty path")
	}
	if strings.ContainsRune(p, '\x00') {
		return fmt.Errorf("path contains a NUL byte")
	}
	if strings.Contains(p, `\`) {
		return fmt.Errorf("path must not contain backslashes")
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("absolute paths are not allowed")
	}
	if len(p) >= 2 && p[1] == ':' {
		return fmt.Errorf("drive-letter paths are not allowed")
	}
	for seg := range strings.SplitSeq(p, "/") {
		switch seg {
		case "":
			return fmt.Errorf("path contains an empty segment")
		case ".":
			return fmt.Errorf("path contains a \".\" segment")
		case "..":
			return fmt.Errorf("path contains a \"..\" segment (directory traversal risk)")
		}
	}
	if cleaned := path.Clean(p); cleaned != p {
		return fmt.Errorf("path is not in canonical form (%s)", cleaned)
	}
	return nil
}

// SafeJoin 把物料内的相对路径拼到 root 下，并再次确认结果没有越界。
func SafeJoin(root, rel string) (string, error) {
	if err := ValidateBundlePath(rel); err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("artifact: failed to resolve root directory %s: %w", root, err)
	}
	dst := filepath.Join(absRoot, filepath.FromSlash(rel))
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return "", fmt.Errorf("artifact: failed to resolve target path %s: %w", dst, err)
	}
	if absDst != absRoot && !strings.HasPrefix(absDst, absRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("artifact: path %q escapes root directory %s", rel, root)
	}
	return absDst, nil
}
