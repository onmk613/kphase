package jsonx

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestJSONImportPolicy enforces the project policy: business code imports only
// internal/jsonx. encoding/json/v2 and encoding/json/jsontext are implementation
// details of this package, and encoding/json (v1) is allowed only in the frozen
// digest helper.
func TestJSONImportPolicy(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	frozen := filepath.Join(root, "internal", "jsonx", "frozen.go")
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		inJSONX := strings.HasPrefix(rel, "internal/jsonx/")

		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			switch p {
			case "encoding/json":
				if path != frozen {
					t.Errorf("%s imports encoding/json (v1); use internal/jsonx", rel)
				}
			case "encoding/json/v2", "encoding/json/jsontext":
				if !inJSONX {
					t.Errorf("%s imports %s directly; use internal/jsonx", rel, p)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
