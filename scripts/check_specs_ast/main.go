package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var specIDPattern = regexp.MustCompile(`^[BE][0-9]+$`)

// extractSpecIDs 通过 Go AST 提取 conformance 测试中真实引用的 Spec 编号（B*/E*），
// 严格忽略注释、普通字符串字面量，并拒绝 `_ = ... spec:` 形式的无执行占位赋值（R44）。
func extractSpecIDs(targetPath, specNum string) ([]string, error) {
	files, err := collectTestFiles(targetPath)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	ids := make(map[string]struct{})
	prefix := "TestSpec" + specNum + "_"

	for _, filePath := range files {
		fileAST, err := parser.ParseFile(fset, filePath, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", filePath, err)
		}

		var placeholderErr error
		ast.Inspect(fileAST, func(n ast.Node) bool {
			if placeholderErr != nil {
				return false
			}
			switch node := n.(type) {
			case *ast.AssignStmt:
				if hasBlankLHS(node) && containsSpecKeyValue(node.Rhs) {
					pos := fset.Position(node.Pos())
					placeholderErr = fmt.Errorf("%s:%d: placeholder '_ = ... spec:' assignment is forbidden", pos.Filename, pos.Line)
					return false
				}
			case *ast.FuncDecl:
				if node.Recv == nil && strings.HasPrefix(node.Name.Name, prefix) {
					rest := strings.TrimPrefix(node.Name.Name, prefix)
					for _, part := range strings.Split(rest, "_") {
						if specIDPattern.MatchString(part) {
							ids[part] = struct{}{}
						}
					}
				}
			case *ast.CompositeLit:
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					ident, ok := kv.Key.(*ast.Ident)
					if !ok || ident.Name != "spec" {
						continue
					}
					lit, ok := kv.Value.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					val, unqErr := strconv.Unquote(lit.Value)
					if unqErr == nil && specIDPattern.MatchString(val) {
						ids[val] = struct{}{}
					}
				}
			}
			return true
		})
		if placeholderErr != nil {
			return nil, placeholderErr
		}
	}

	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

func collectTestFiles(targetPath string) ([]string, error) {
	info, err := os.Stat(targetPath)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", targetPath, err)
	}
	if !info.IsDir() {
		if strings.HasSuffix(targetPath, "_test.go") {
			return []string{targetPath}, nil
		}
		return nil, nil
	}
	var files []string
	err = filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.go") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", targetPath, err)
	}
	sort.Strings(files)
	return files, nil
}

func hasBlankLHS(stmt *ast.AssignStmt) bool {
	for _, expr := range stmt.Lhs {
		if ident, ok := expr.(*ast.Ident); ok && ident.Name == "_" {
			return true
		}
	}
	return false
}

func containsSpecKeyValue(exprs []ast.Expr) bool {
	found := false
	for _, expr := range exprs {
		ast.Inspect(expr, func(n ast.Node) bool {
			if found {
				return false
			}
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if ident, ok := kv.Key.(*ast.Ident); ok && ident.Name == "spec" {
				found = true
				return false
			}
			return true
		})
	}
	return found
}

func main() {
	specNum := flag.String("num", "", "3-digit spec number, e.g. 001")
	target := flag.String("target", "", "conformance directory or _test.go file")
	flag.Parse()

	if *specNum == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "usage: check_specs_ast -num 001 -target conformance/spec001_...")
		os.Exit(2)
	}

	ids, err := extractSpecIDs(*target, *specNum)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
	for _, id := range ids {
		fmt.Println(id)
	}
}
