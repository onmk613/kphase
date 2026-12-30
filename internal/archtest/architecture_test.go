package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/onmk613/kphase/"

// collectImports 返回仓库内非测试 Go 文件的内部依赖：包目录（相对仓库根）→ 内部 import。
// 只扫描 internal/ 与 cmd/；测试文件不参与，因为测试可以使用测试替身与辅助包。
func collectImports(t *testing.T) map[string][]string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	imports := make(map[string][]string)
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			switch d.Name() {
			case "bin", "dist", "vendor", "testdata":
				if path != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !strings.HasPrefix(rel, "internal/") && !strings.HasPrefix(rel, "cmd/") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(filepath.Dir(rel))
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !strings.HasPrefix(p, modulePath) {
				continue
			}
			imports[pkg] = append(imports[pkg], strings.TrimPrefix(p, modulePath))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return imports
}

func isPkgOrSubpkg(pkg, prefix string) bool {
	return pkg == prefix || strings.HasPrefix(pkg, prefix+"/")
}

// requireImportersAllowed 固定“某层只能被白名单里的层导入”。
func requireImportersAllowed(t *testing.T, imports map[string][]string, target string, allowed func(pkg string) bool) {
	t.Helper()
	for pkg, deps := range imports {
		for _, dep := range deps {
			if isPkgOrSubpkg(dep, target) && !allowed(pkg) {
				t.Errorf("%s imports %s: forbidden dependency direction; see docs/architecture.md", pkg, dep)
			}
		}
	}
}

// TestOrchestrationLayerDependencies 固定分层方向：领域/组件库不得依赖编排层，
// CLI 不得被非 CLI 包反向依赖，install / phase 只能被其上层使用。
func TestOrchestrationLayerDependencies(t *testing.T) {
	imports := collectImports(t)

	requireImportersAllowed(t, imports, "internal/install", func(pkg string) bool {
		return isPkgOrSubpkg(pkg, "internal/install") || isPkgOrSubpkg(pkg, "internal/cli") || isPkgOrSubpkg(pkg, "cmd")
	})
	requireImportersAllowed(t, imports, "internal/cli", func(pkg string) bool {
		return isPkgOrSubpkg(pkg, "internal/cli") || isPkgOrSubpkg(pkg, "cmd")
	})
	requireImportersAllowed(t, imports, "internal/phase", func(pkg string) bool {
		return isPkgOrSubpkg(pkg, "internal/phase") || isPkgOrSubpkg(pkg, "internal/install") ||
			isPkgOrSubpkg(pkg, "internal/cli") || isPkgOrSubpkg(pkg, "cmd")
	})
}

// TestPhaseImplementationsDoNotImportEachOther 固定 phase 之间的隔离：
// 每个 phase 只依赖 phase 框架和组件库，不直接调用另一个 phase。
// internal/phase/builtin 是组合根，允许导入全部实现。
func TestPhaseImplementationsDoNotImportEachOther(t *testing.T) {
	imports := collectImports(t)
	for pkg, deps := range imports {
		if !strings.HasPrefix(pkg, "internal/phase/") || pkg == "internal/phase/builtin" {
			continue
		}
		for _, dep := range deps {
			if strings.HasPrefix(dep, "internal/phase/") && dep != pkg {
				t.Errorf("%s imports another phase implementation %s; phases must not depend on each other", pkg, dep)
			}
		}
	}
}

// TestBininstallStaysCallerNeutral 固定通用二进制安装库的边界：它不得依赖
// 任何具体组件库（例如 kubelet）或编排层。runtime/kubelet 等调用方依赖它，
// 反向依赖会把通用库重新绑回某个领域包。
func TestBininstallStaysCallerNeutral(t *testing.T) {
	imports := collectImports(t)
	forbidden := []string{"internal/kubelet", "internal/phase", "internal/install", "internal/cli"}
	for _, dep := range imports["internal/bininstall"] {
		for _, bad := range forbidden {
			if isPkgOrSubpkg(dep, bad) {
				t.Errorf("internal/bininstall imports %s; the shared binary installer must stay caller-neutral", dep)
			}
		}
	}
}
