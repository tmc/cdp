package cdp_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const (
	internalChromedpImport = "github.com/tmc/cdp/internal/chromedp"
	upstreamChromedpImport = "github.com/chromedp/chromedp"
)

// TestMarkdownLinksAndImportPaths checks that every relative markdown link and
// github.com/tmc/cdp/... package reference in tracked markdown files resolves
// to an existing file or directory.
func TestMarkdownLinksAndImportPaths(t *testing.T) {
	files := trackedMarkdownFiles(t)
	linkRE := regexp.MustCompile(`\[[^]]*\]\(([^)]+)\)`)
	pkgRE := regexp.MustCompile(`github\.com/tmc/cdp/([A-Za-z0-9_./-]+)`)

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(data)

		for _, m := range linkRE.FindAllStringSubmatch(text, -1) {
			raw := strings.TrimSpace(m[1])
			if raw == "" || strings.HasPrefix(raw, "#") ||
				strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") {
				continue
			}
			// Strip optional link title and fragment.
			if fields := strings.Fields(raw); len(fields) > 0 {
				raw = fields[0]
			}
			target := strings.Split(raw, "#")[0]
			if target == "" {
				continue
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(file), target))
			if _, err := os.Stat(resolved); err != nil {
				t.Errorf("%s: broken relative link %q (resolved %s): %v", file, m[1], resolved, err)
			}
		}

		for _, m := range pkgRE.FindAllStringSubmatch(text, -1) {
			rel := strings.TrimRight(m[1], ".,;:)`'\"")
			if i := strings.Index(rel, "@"); i >= 0 {
				rel = rel[:i]
			}
			if rel == "" || strings.Contains(rel, "*") || strings.Contains(rel, "<") {
				continue
			}
			// Allow references to files or directories within the module.
			if _, err := os.Stat(rel); err != nil {
				t.Errorf("%s: dead module path reference github.com/tmc/cdp/%s", file, rel)
			}
		}
	}
}

// TestChromedpImportBoundary enforces that internal/chromedp and upstream
// github.com/chromedp/chromedp are never mixed in the same package, and that
// only cdpscripttest / cmd/cdpscripttest import upstream chromedp.
func TestChromedpImportBoundary(t *testing.T) {
	fset := token.NewFileSet()
	pkgImports := map[string]map[string]bool{}

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "testdata" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		if pkgImports[dir] == nil {
			pkgImports[dir] = map[string]bool{}
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if p == internalChromedpImport || strings.HasPrefix(p, internalChromedpImport+"/") {
				pkgImports[dir]["internal"] = true
			}
			if p == upstreamChromedpImport || strings.HasPrefix(p, upstreamChromedpImport+"/") {
				pkgImports[dir]["upstream"] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for dir, seen := range pkgImports {
		if seen["internal"] && seen["upstream"] {
			t.Errorf("package %s mixes %s and %s", dir, internalChromedpImport, upstreamChromedpImport)
		}
		isScriptTest := dir == "cdpscripttest" || strings.HasPrefix(dir, "cdpscripttest/") || dir == "cmd/cdpscripttest"
		if isScriptTest && seen["internal"] {
			t.Errorf("package %s must use %s, not %s", dir, upstreamChromedpImport, internalChromedpImport)
		}
		if !isScriptTest && seen["upstream"] {
			t.Errorf("package %s must use %s, not %s", dir, internalChromedpImport, upstreamChromedpImport)
		}
	}
}

// TestChromedpNoGoGenerate ensures the vendored internal/chromedp/kb and
// internal/chromedp/device packages do not retain upstream //go:generate
// directives that fetch from external sources during go generate ./...
func TestChromedpNoGoGenerate(t *testing.T) {
	for _, dir := range []string{"internal/chromedp/kb", "internal/chromedp/device"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			for i, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "//go:generate") {
					t.Errorf("%s:%d: unexpected //go:generate directive in vendored chromedp", path, i+1)
				}
			}
		}
	}
}

func trackedMarkdownFiles(t *testing.T) []string {
	t.Helper()
	if _, err := os.Stat(".git"); err != nil {
		t.Skip("skipping tracked markdown check outside git checkout")
	}
	cmd := exec.Command("git", "ls-files", "*.md")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files *.md: %v", err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, err := os.Stat(line); err != nil {
			continue // deleted in working tree
		}
		files = append(files, line)
	}
	return files
}
