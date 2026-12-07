package cdp_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
