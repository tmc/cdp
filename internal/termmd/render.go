// Package termmd renders Markdown as readable plain text for terminals.
package termmd

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	orderedListRE = regexp.MustCompile(`^(\s*)\d+\.\s+(.*)$`)
	bulletListRE  = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	boldRE        = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	italicRE      = regexp.MustCompile(`\*([^*]+)\*`)
)

// RenderMarkdown converts markdown to terminal-friendly text.
func RenderMarkdown(md string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out strings.Builder
	var inFence bool
	var fenceMarker string

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if inFence {
			if strings.HasPrefix(trimmed, fenceMarker) {
				inFence = false
				fenceMarker = ""
				out.WriteString("\n")
				continue
			}
			out.WriteString("    ")
			out.WriteString(line)
			out.WriteString("\n")
			continue
		}

		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenceMarker = trimmed[:3]
			lang := strings.TrimSpace(trimmed[3:])
			out.WriteString("\n")
			if lang != "" {
				fmt.Fprintf(&out, "$ # %s\n", lang)
			}
			inFence = true
			continue
		}

		if trimmed == "" {
			out.WriteString("\n")
			continue
		}

		// ATX headings.
		if strings.HasPrefix(trimmed, "#") {
			level := 0
			for level < len(trimmed) && trimmed[level] == '#' {
				level++
			}
			if level <= 6 && level < len(trimmed) && trimmed[level] == ' ' {
				text := formatInline(strings.TrimSpace(trimmed[level+1:]))
				fmt.Fprintf(&out, "\n%s %s\n\n", strings.Repeat("#", level), text)
				continue
			}
		}

		// Indented code blocks (4 spaces or leading tab).
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			out.WriteString("    ")
			out.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "    "), "\t"))
			out.WriteString("\n")
			continue
		}

		// Bullet or ordered list items.
		if m := bulletListRE.FindStringSubmatch(line); m != nil {
			indent := strings.Repeat(" ", len(m[1])+2)
			fmt.Fprintf(&out, "%s• %s\n", indent, formatInline(m[2]))
			continue
		}
		if m := orderedListRE.FindStringSubmatch(line); m != nil {
			indent := strings.Repeat(" ", len(m[1])+2)
			fmt.Fprintf(&out, "%s• %s\n", indent, formatInline(m[2]))
			continue
		}

		out.WriteString(formatInline(trimmed))
		out.WriteString("\n")
	}

	return out.String(), nil
}

func formatInline(s string) string {
	s = boldRE.ReplaceAllStringFunc(s, func(m string) string {
		inner := strings.TrimPrefix(strings.TrimSuffix(m, "**"), "**")
		inner = strings.TrimPrefix(strings.TrimSuffix(inner, "__"), "__")
		return "_" + inner + "_"
	})
	s = italicRE.ReplaceAllString(s, "_${1}_")
	return s
}
