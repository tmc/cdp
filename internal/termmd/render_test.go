package termmd

import (
	"strings"
	"testing"
)

func TestRenderMarkdown(t *testing.T) {
	input := "# Hello\n\nSome **bold** and *italic* text with [a link](https://example.com).\n\n- first\n- second\n\n```go\nfmt.Println(\"hi\")\n```\n"
	got, err := RenderMarkdown(input)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	for _, want := range []string{
		"# Hello",
		"_bold_",
		"_italic_",
		"[a link](https://example.com)",
		"  • first",
		"  • second",
		"$ # go",
		"    fmt.Println(\"hi\")",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderMarkdown output missing %q:\n%s", want, got)
		}
	}
}
