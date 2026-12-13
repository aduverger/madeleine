package arch_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "github.com/aduverger/madeleine/"

var allowedInternalImports = map[string][]string{
	"cmd/madeleine":        {"internal/cli"},
	"internal/repopath":    {},
	"internal/gitcmd":      {},
	"internal/store":       {},
	"internal/madeleine":   {"internal/store", "internal/gitcmd", "internal/repopath"},
	"internal/format":      {"internal/madeleine"},
	"internal/rpc":         {"internal/madeleine", "internal/format"},
	"internal/mcp":         {"internal/madeleine", "internal/format"},
	"internal/harness/agy": {"internal/madeleine", "internal/format", "internal/gitcmd"},
	"internal/cli":         {"internal/madeleine", "internal/rpc", "internal/mcp", "internal/harness/agy", "internal/gitcmd"},
}

var (
	execAllowedPackages   = map[string]bool{"internal/gitcmd": true, "internal/harness/agy": true}
	sqliteAllowedPackages = map[string]bool{"internal/store": true}
)

func TestPackageImportBoundaries(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	packages := discoverGoPackages(t, root, "cmd", "internal")
	if len(packages) == 0 {
		t.Fatal("discovered zero Go packages under cmd/ and internal/")
	}

	discovered := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		discovered[pkg] = true
		allowed, ok := allowedInternalImports[pkg]
		if !ok {
			t.Errorf("package %s is not registered in allowedInternalImports; add explicit DAG rules in test/arch/boundaries_test.go and .golangci.yml", pkg)
			continue
		}

		files := nonTestGoFiles(t, filepath.Join(root, filepath.FromSlash(pkg)))
		for _, file := range files {
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse imports %s: %v", file, err)
			}
			relFile := relSlash(t, root, file)
			for _, spec := range parsed.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatalf("unquote import in %s: %v", relFile, err)
				}
				if imp == "os/exec" && !execAllowedPackages[pkg] {
					t.Errorf("%s imports os/exec (only internal/gitcmd and internal/harness/agy may run subprocesses)", relFile)
				}
				if imp == "modernc.org/sqlite" && !sqliteAllowedPackages[pkg] {
					t.Errorf("%s imports modernc.org/sqlite (only internal/store may import SQLite)", relFile)
				}
				if target, isInternal := strings.CutPrefix(imp, modulePrefix); isInternal {
					if !slices.Contains(allowed, target) {
						t.Errorf("%s imports %s, which is outside allowed imports for %s (%v)", relFile, target, pkg, allowed)
					}
				}
			}
		}
	}

	for pkg := range allowedInternalImports {
		if !discovered[pkg] {
			t.Errorf("allowedInternalImports contains stale package %s that no longer exists", pkg)
		}
	}
}

func TestExportedInterfacesMatchSnapshot(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	actual := renderInterfacesSnapshot(t, root)
	snapshotPath := filepath.Join(root, "docs", "interfaces.txt")

	if os.Getenv("UPDATE_INTERFACES") == "1" {
		if err := os.WriteFile(snapshotPath, []byte(actual), 0o644); err != nil {
			t.Fatalf("write %s: %v", snapshotPath, err)
		}
		return
	}

	raw, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read %s (run UPDATE_INTERFACES=1 go test ./test/arch to generate): %v", snapshotPath, err)
	}
	expected := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if actual != expected {
		t.Fatalf("exported internal interfaces drifted from docs/interfaces.txt:\n%s\nIf this interface change is intentional, run:\n  UPDATE_INTERFACES=1 go test ./test/arch", firstLineDiff(expected, actual))
	}
}

func TestPiHarnessStaysThin(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	piDir := filepath.Join(root, "harnesses", "pi")
	entries, err := os.ReadDir(piDir)
	if err != nil {
		t.Fatalf("read harnesses/pi: %v", err)
	}

	type forbiddenPattern struct {
		name        string
		pattern     *regexp.Regexp
		allowInFile map[string]bool
	}
	checks := []forbiddenPattern{
		{
			name:    "XML block construction (<madeleine-context trust=...>)",
			pattern: regexp.MustCompile(`<madeleine-context\s+trust=`),
		},
		{
			name:        "closing </madeleine-context> outside transcript stripping",
			pattern:     regexp.MustCompile(`</madeleine-context>`),
			allowInFile: map[string]bool{"transcript.ts": true},
		},
		{
			name:    "XML block tags (<madeleine-episode|transcript|search>)",
			pattern: regexp.MustCompile(`</?madeleine-(episode|transcript|search)\b`),
		},
		{
			name:    "summary prompt or parser duplication",
			pattern: regexp.MustCompile(`Summarize this coding-agent|Respond with JSON|\bparseSummary\b|\bbuildSummaryPrompt\b`),
		},
		{
			name:    "git history/diff/patch/merge-base inspection (must live in Go)",
			pattern: regexp.MustCompile(`(?s)(?:["']git["'].{0,120}["'](?:log|diff-tree|patch-id|merge-base)["']|\bgit\s+(?:log|diff-tree|patch-id|merge-base)\b)`),
		},
	}

	checkedFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".ts") {
			continue
		}
		if strings.HasSuffix(name, ".test.ts") || name == "test-helper.ts" || name == "vitest.config.ts" {
			continue
		}
		checkedFiles++
		content, err := os.ReadFile(filepath.Join(piDir, name))
		if err != nil {
			t.Fatalf("read harnesses/pi/%s: %v", name, err)
		}
		source := string(content)
		for _, check := range checks {
			if check.allowInFile[name] {
				continue
			}
			if check.pattern.MatchString(source) {
				t.Errorf("harnesses/pi/%s violates thin-adapter guardrail: %s", name, check.name)
			}
		}
	}
	if checkedFiles == 0 {
		t.Fatal("discovered zero production TypeScript files in harnesses/pi")
	}
}

func renderInterfacesSnapshot(t *testing.T, root string) string {
	t.Helper()

	packages := discoverGoPackages(t, root, "internal")
	var out strings.Builder
	out.WriteString("# Madeleine Internal Package Interfaces\n")
	out.WriteString("# Auto-generated by `UPDATE_INTERFACES=1 go test ./test/arch`. Do not edit by hand.\n")

	for _, pkg := range packages {
		out.WriteString("\n=== ")
		out.WriteString(pkg)
		out.WriteString(" ===\n")
		out.WriteString(extractPackageInterface(t, filepath.Join(root, filepath.FromSlash(pkg))))
	}
	return out.String()
}

func extractPackageInterface(t *testing.T, dir string) string {
	t.Helper()

	fset := token.NewFileSet()
	files := nonTestGoFiles(t, dir)

	var (
		consts []string
		vars   []string
		funcs  []string
		types  = make(map[string]string)
	)
	methodsByType := make(map[string][]string)

	for _, file := range files {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				switch d.Tok {
				case token.CONST:
					consts = append(consts, extractConsts(t, d)...)
				case token.VAR:
					vars = append(vars, extractVars(t, d)...)
				case token.TYPE:
					for _, spec := range d.Specs {
						ts := spec.(*ast.TypeSpec)
						if !ast.IsExported(ts.Name.Name) {
							continue
						}
						types[ts.Name.Name] = formatExportedType(t, ts)
					}
				}
			case *ast.FuncDecl:
				if !ast.IsExported(d.Name.Name) {
					continue
				}
				sig := formatFuncSignature(t, d)
				if d.Recv == nil || len(d.Recv.List) == 0 {
					funcs = append(funcs, sig)
					continue
				}
				recvName := receiverBaseName(d.Recv.List[0].Type)
				if ast.IsExported(recvName) {
					methodsByType[recvName] = append(methodsByType[recvName], sig)
				}
			}
		}
	}

	sort.Strings(consts)
	sort.Strings(vars)
	sort.Strings(funcs)

	typeNames := make([]string, 0, len(types))
	for name := range types {
		typeNames = append(typeNames, name)
	}
	sort.Strings(typeNames)

	var out strings.Builder
	writeSection := func(lines []string) {
		for _, line := range lines {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	writeSection(consts)
	writeSection(vars)
	writeSection(funcs)
	for _, name := range typeNames {
		out.WriteString(types[name])
		out.WriteByte('\n')
		methods := methodsByType[name]
		sort.Strings(methods)
		for _, m := range methods {
			out.WriteString("    ")
			out.WriteString(m)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func extractConsts(t *testing.T, decl *ast.GenDecl) []string {
	t.Helper()
	var (
		out      []string
		prevType ast.Expr
		usesIota bool
	)
	for _, spec := range decl.Specs {
		vs := spec.(*ast.ValueSpec)
		for _, val := range vs.Values {
			if exprUsesIota(val) {
				usesIota = true
			}
		}
		typ := vs.Type
		if typ != nil {
			prevType = typ
		} else if len(vs.Values) == 0 {
			typ = prevType
		}
		for i, ident := range vs.Names {
			if !ast.IsExported(ident.Name) {
				continue
			}
			var b strings.Builder
			b.WriteString("const ")
			b.WriteString(ident.Name)
			if typ != nil {
				b.WriteByte(' ')
				b.WriteString(formatExpr(t, typ))
			}
			if !usesIota && i < len(vs.Values) {
				b.WriteString(" = ")
				b.WriteString(formatExpr(t, vs.Values[i]))
			}
			out = append(out, b.String())
		}
	}
	return out
}

func exprUsesIota(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == "iota" {
			found = true
			return false
		}
		return !found
	})
	return found
}

func extractVars(t *testing.T, decl *ast.GenDecl) []string {
	t.Helper()
	var out []string
	for _, spec := range decl.Specs {
		vs := spec.(*ast.ValueSpec)
		for _, ident := range vs.Names {
			if !ast.IsExported(ident.Name) {
				continue
			}
			line := "var " + ident.Name
			if vs.Type != nil {
				line += " " + formatExpr(t, vs.Type)
			}
			out = append(out, line)
		}
	}
	return out
}

func formatExportedType(t *testing.T, spec *ast.TypeSpec) string {
	t.Helper()

	cleaned := &ast.TypeSpec{
		Name:       spec.Name,
		TypeParams: spec.TypeParams,
		Assign:     spec.Assign,
		Type:       filterExportedTypeExpr(spec.Type),
	}
	decl := &ast.GenDecl{
		Tok:   token.TYPE,
		Specs: []ast.Spec{cleaned},
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), decl); err != nil {
		t.Fatalf("format type %s: %v", spec.Name.Name, err)
	}
	return buf.String()
}

func filterExportedTypeExpr(expr ast.Expr) ast.Expr {
	st, ok := expr.(*ast.StructType)
	if !ok {
		return expr
	}
	var exported []*ast.Field
	if st.Fields != nil {
		for _, field := range st.Fields.List {
			if len(field.Names) == 0 {
				if ast.IsExported(receiverBaseName(field.Type)) {
					exported = append(exported, &ast.Field{Type: field.Type, Tag: field.Tag})
				}
				continue
			}
			var names []*ast.Ident
			for _, name := range field.Names {
				if ast.IsExported(name.Name) {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				exported = append(exported, &ast.Field{Names: names, Type: field.Type, Tag: field.Tag})
			}
		}
	}
	return &ast.StructType{
		Fields: &ast.FieldList{List: exported},
	}
}

func formatFuncSignature(t *testing.T, decl *ast.FuncDecl) string {
	t.Helper()
	sig := &ast.FuncDecl{
		Recv: decl.Recv,
		Name: decl.Name,
		Type: decl.Type,
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), sig); err != nil {
		t.Fatalf("format func %s: %v", decl.Name.Name, err)
	}
	return buf.String()
}

func formatExpr(t *testing.T, expr ast.Expr) string {
	t.Helper()
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), expr); err != nil {
		t.Fatalf("format expr: %v", err)
	}
	return buf.String()
}

func receiverBaseName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverBaseName(e.X)
	case *ast.IndexExpr:
		return receiverBaseName(e.X)
	case *ast.IndexListExpr:
		return receiverBaseName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.Ident:
		return e.Name
	default:
		return ""
	}
}

func discoverGoPackages(t *testing.T, root string, subtrees ...string) []string {
	t.Helper()
	seen := make(map[string]bool)
	for _, sub := range subtrees {
		base := filepath.Join(root, sub)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			seen[relSlash(t, root, filepath.Dir(path))] = true
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	pkgs := make([]string, 0, len(seen))
	for pkg := range seen {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	return pkgs
}

func nonTestGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func relSlash(t *testing.T, root, path string) string {
	t.Helper()
	rel, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatalf("rel path %s: %v", path, err)
	}
	return filepath.ToSlash(rel)
}

func firstLineDiff(expected, actual string) string {
	expLines := strings.Split(expected, "\n")
	actLines := strings.Split(actual, "\n")
	limit := min(len(expLines), len(actLines))
	for i := range limit {
		if expLines[i] != actLines[i] {
			return fmt.Sprintf("first difference at line %d:\n- expected: %s\n+ actual:   %s", i+1, expLines[i], actLines[i])
		}
	}
	return fmt.Sprintf("line count differs: expected %d lines, got %d lines", len(expLines), len(actLines))
}
