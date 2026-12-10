package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// legacyScanEntries are the scanner and scan-state entry points that carry
// no catalog writer token: kept for tools and tests, never for the site.
var legacyScanEntries = map[string]bool{
	"ScanArchive": true, "ProcessBook": true, "ScanAll": true, "GetOrCreateCatalog": true,
	"UpdateScanProgress": true, "MarkArchiveAsScanned": true, "MarkArchiveAsUnscanned": true,
	"DeleteBooksByArchive": true,
}

// The site's handlers and startup (this package and cmd/gopds) reach the
// scanner only through the entry points that carry the catalog writer's
// token: a call or a method value of a legacy one, which would write the
// catalog unfenced, fails here. (Phase 4 re-review 2.)
func TestTheSiteReachesNoUnfencedScanEntryPoint(t *testing.T) {
	for _, dir := range []string{".", filepath.Join("..", "cmd", "gopds")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, parseErr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && legacyScanEntries[sel.Sel.Name] {
					t.Errorf("%s: the site reaches %s, which carries no catalog writer token",
						fset.Position(sel.Pos()), sel.Sel.Name)
				}
				return true
			})
		}
	}
}
