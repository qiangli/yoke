package testguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestTestMainCleanup(t *testing.T) {
	root := os.DirFS("../..")
	files := token.NewFileSet()
	err := fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != "." {
			switch entry.Name() {
			case ".git", "vendor", "testdata":
				return fs.SkipDir
			}
			// Nested modules have their own test suites.
			if _, err := fs.Stat(root, path+"/go.mod"); err == nil {
				return fs.SkipDir
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		source, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(files, path, source, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			main, ok := decl.(*ast.FuncDecl)
			if !ok || main.Recv != nil || main.Name.Name != "TestMain" || main.Body == nil {
				continue
			}
			params := main.Type.Params.List
			if len(params) != 1 || len(params[0].Names) != 1 {
				continue
			}
			hasDefer, exitsWithRun := false, false
			ast.Inspect(main.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncLit:
					return false // Its defers belong to a different function.
				case *ast.DeferStmt:
					hasDefer = true
				case *ast.CallExpr:
					if isSelectorCall(node, "os", "Exit", 1) &&
						isSelectorCall(node.Args[0], params[0].Names[0].Name, "Run", 0) {
						exitsWithRun = true
					}
				}
				return true
			})
			if hasDefer && exitsWithRun {
				t.Errorf("%s: os.Exit(m.Run()) skips TestMain defers. Save m.Run()'s return code, run cleanup explicitly, then call os.Exit(code).", files.Position(main.Pos()))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func isSelectorCall(expr ast.Expr, receiver, method string, argCount int) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != argCount {
		return false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != method {
		return false
	}
	ident, ok := ast.Unparen(selector.X).(*ast.Ident)
	return ok && ident.Name == receiver
}
