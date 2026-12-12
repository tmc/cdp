// Package htmltomd converts HTML to GitHub-flavored Markdown.
package htmltomd

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Convert converts an HTML string to GitHub-flavored Markdown.
func Convert(src string) (string, error) {
	return convertHTML(src, "")
}

// ConvertDomain converts HTML to Markdown, resolving relative links against domain.
func ConvertDomain(src, domain string) (string, error) {
	return convertHTML(src, domain)
}

func convertHTML(src, domain string) (string, error) {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return "", err
	}
	var baseURL *url.URL
	if domain != "" {
		raw := domain
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		if u, err := url.Parse(raw); err == nil {
			baseURL = u
		}
	}
	w := &walker{baseURL: baseURL}
	w.walk(doc)
	return normalizeOutput(w.buf.String()), nil
}

type walker struct {
	baseURL    *url.URL
	buf        strings.Builder
	listStack  []listState
	inPre      bool
	quoteDepth int
}

type listState struct {
	ordered bool
	index   int
}

func (w *walker) walk(n *html.Node) {
	switch n.Type {
	case html.DocumentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.walk(c)
		}
	case html.TextNode:
		w.writeText(n.Data)
	case html.ElementNode:
		w.walkElement(n)
	}
}

func (w *walker) walkChildren(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c)
	}
}

func (w *walker) walkElement(n *html.Node) {
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Head, atom.Iframe, atom.Svg:
		return

	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level := int(n.Data[1] - '0')
		text := strings.TrimSpace(w.renderInline(n))
		if text == "" {
			return
		}
		w.ensureBlankLine()
		w.writeQuotePrefix()
		w.buf.WriteString(strings.Repeat("#", level))
		w.buf.WriteByte(' ')
		w.buf.WriteString(text)
		w.buf.WriteString("\n\n")

	case atom.P:
		text := strings.TrimSpace(w.renderInline(n))
		if text == "" {
			return
		}
		w.ensureBlankLine()
		w.writeQuotedLines(text)
		w.buf.WriteString("\n\n")

	case atom.Br:
		w.buf.WriteString("  \n")
		w.writeQuotePrefix()

	case atom.Hr:
		w.ensureBlankLine()
		w.writeQuotePrefix()
		w.buf.WriteString("---\n\n")

	case atom.Strong, atom.B:
		text := strings.TrimSpace(w.renderInline(n))
		if text != "" {
			w.buf.WriteString("**")
			w.buf.WriteString(text)
			w.buf.WriteString("**")
		}

	case atom.Em, atom.I:
		text := strings.TrimSpace(w.renderInline(n))
		if text != "" {
			w.buf.WriteByte('*')
			w.buf.WriteString(text)
			w.buf.WriteByte('*')
		}

	case atom.Del, atom.S, atom.Strike:
		text := strings.TrimSpace(w.renderInline(n))
		if text != "" {
			w.buf.WriteString("~~")
			w.buf.WriteString(text)
			w.buf.WriteString("~~")
		}

	case atom.Code:
		if w.inPre {
			w.walkChildren(n)
			return
		}
		text := rawText(n)
		if text == "" {
			return
		}
		fence := inlineCodeFence(text)
		w.buf.WriteString(fence)
		if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
			w.buf.WriteByte(' ')
			w.buf.WriteString(text)
			w.buf.WriteByte(' ')
		} else {
			w.buf.WriteString(text)
		}
		w.buf.WriteString(fence)

	case atom.Pre:
		lang := codeLanguage(n)
		code := rawText(n)
		code = strings.TrimPrefix(code, "\n")
		code = strings.TrimRight(code, "\n")
		fence := codeBlockFence(code)
		w.ensureBlankLine()
		w.writeQuotePrefix()
		w.buf.WriteString(fence)
		w.buf.WriteString(lang)
		w.buf.WriteByte('\n')
		for _, line := range strings.Split(code, "\n") {
			w.writeQuotePrefix()
			w.buf.WriteString(line)
			w.buf.WriteByte('\n')
		}
		w.writeQuotePrefix()
		w.buf.WriteString(fence)
		w.buf.WriteString("\n\n")

	case atom.A:
		href := strings.TrimSpace(attr(n, "href"))
		text := strings.TrimSpace(w.renderInline(n))
		if href == "" {
			w.buf.WriteString(text)
			return
		}
		href = w.resolveURL(href)
		if text == "" {
			text = href
		}
		w.buf.WriteByte('[')
		w.buf.WriteString(text)
		w.buf.WriteString("](")
		w.buf.WriteString(href)
		w.buf.WriteByte(')')

	case atom.Img:
		src := strings.TrimSpace(attr(n, "src"))
		alt := strings.TrimSpace(attr(n, "alt"))
		if src == "" {
			return
		}
		src = w.resolveURL(src)
		w.buf.WriteString("![")
		w.buf.WriteString(alt)
		w.buf.WriteString("](")
		w.buf.WriteString(src)
		w.buf.WriteByte(')')

	case atom.Blockquote:
		w.ensureBlankLine()
		w.quoteDepth++
		w.walkChildren(n)
		w.quoteDepth--
		w.ensureBlankLine()

	case atom.Ul, atom.Ol:
		if len(w.listStack) == 0 {
			w.ensureBlankLine()
		} else {
			w.ensureNewline()
		}
		start := 0
		if n.DataAtom == atom.Ol {
			if s, err := strconv.Atoi(attr(n, "start")); err == nil && s > 0 {
				start = s - 1
			}
		}
		w.listStack = append(w.listStack, listState{
			ordered: n.DataAtom == atom.Ol,
			index:   start,
		})
		w.walkChildren(n)
		w.listStack = w.listStack[:len(w.listStack)-1]
		if len(w.listStack) == 0 {
			w.ensureBlankLine()
		}

	case atom.Li:
		if len(w.listStack) == 0 {
			w.walkChildren(n)
			return
		}
		depth := len(w.listStack) - 1
		st := &w.listStack[depth]
		w.ensureNewline()
		w.writeQuotePrefix()
		w.buf.WriteString(strings.Repeat("  ", depth))
		if st.ordered {
			st.index++
			w.buf.WriteString(strconv.Itoa(st.index))
			w.buf.WriteString(". ")
		} else {
			w.buf.WriteString("- ")
		}
		var inlineBuf strings.Builder
		var nested []*html.Node
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && (c.DataAtom == atom.Ul || c.DataAtom == atom.Ol) {
				nested = append(nested, c)
				continue
			}
			if c.Type == html.ElementNode && c.DataAtom == atom.Input && attr(c, "type") == "checkbox" {
				if hasAttr(c, "checked") {
					inlineBuf.WriteString("[x] ")
				} else {
					inlineBuf.WriteString("[ ] ")
				}
				continue
			}
			sub := &walker{baseURL: w.baseURL}
			sub.walk(c)
			inlineBuf.WriteString(sub.buf.String())
		}
		text := strings.TrimSpace(collapseBlockSpacing(inlineBuf.String()))
		w.buf.WriteString(text)
		w.buf.WriteByte('\n')
		for _, subList := range nested {
			w.walkElement(subList)
		}

	case atom.Table:
		w.renderTable(n)

	case atom.Div, atom.Section, atom.Article, atom.Main, atom.Header, atom.Footer, atom.Nav, atom.Aside, atom.Figure, atom.Figcaption:
		w.ensureNewline()
		w.walkChildren(n)
		w.ensureNewline()

	default:
		w.walkChildren(n)
	}
}

func (w *walker) renderTable(table *html.Node) {
	var rows [][]string
	var aligns []string
	var collectRows func(*html.Node)
	collectRows = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Thead, atom.Tbody, atom.Tfoot:
				collectRows(c)
			case atom.Tr:
				var cells []string
				var rowAligns []string
				for cell := c.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type == html.ElementNode && (cell.DataAtom == atom.Th || cell.DataAtom == atom.Td) {
						text := strings.TrimSpace(w.renderInline(cell))
						text = strings.ReplaceAll(text, "\n", " ")
						text = strings.ReplaceAll(text, "|", `\|`)
						cells = append(cells, text)
						rowAligns = append(rowAligns, strings.ToLower(strings.TrimSpace(attr(cell, "align"))))
					}
				}
				if len(cells) > 0 {
					if len(rows) == 0 {
						aligns = rowAligns
					}
					rows = append(rows, cells)
				}
			}
		}
	}
	collectRows(table)
	if len(rows) == 0 {
		return
	}

	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}

	w.ensureBlankLine()
	writeRow := func(r []string) {
		w.writeQuotePrefix()
		w.buf.WriteString("|")
		for i := 0; i < cols; i++ {
			cell := ""
			if i < len(r) {
				cell = r[i]
			}
			w.buf.WriteByte(' ')
			w.buf.WriteString(cell)
			w.buf.WriteString(" |")
		}
		w.buf.WriteByte('\n')
	}

	writeRow(rows[0])
	w.writeQuotePrefix()
	w.buf.WriteString("|")
	for i := 0; i < cols; i++ {
		sep := "---"
		if i < len(aligns) {
			switch aligns[i] {
			case "left":
				sep = ":---"
			case "right":
				sep = "---:"
			case "center":
				sep = ":---:"
			}
		}
		w.buf.WriteByte(' ')
		w.buf.WriteString(sep)
		w.buf.WriteString(" |")
	}
	w.buf.WriteByte('\n')

	for _, r := range rows[1:] {
		writeRow(r)
	}
	w.buf.WriteByte('\n')
}

func (w *walker) renderInline(n *html.Node) string {
	sub := &walker{baseURL: w.baseURL}
	sub.walkChildren(n)
	return sub.buf.String()
}

func (w *walker) writeText(s string) {
	if w.inPre {
		w.buf.WriteString(s)
		return
	}
	collapsed := collapseSpaces(s)
	if collapsed == "" {
		return
	}
	if collapsed == " " {
		cur := w.buf.String()
		if len(cur) == 0 || cur[len(cur)-1] == '\n' || cur[len(cur)-1] == ' ' {
			return
		}
	}
	if strings.HasPrefix(collapsed, " ") {
		cur := w.buf.String()
		if len(cur) == 0 || cur[len(cur)-1] == '\n' || cur[len(cur)-1] == ' ' {
			collapsed = strings.TrimLeft(collapsed, " ")
		}
	}
	w.buf.WriteString(collapsed)
}

func (w *walker) writeQuotePrefix() {
	for i := 0; i < w.quoteDepth; i++ {
		w.buf.WriteString("> ")
	}
}

func (w *walker) writeQuotedLines(s string) {
	if w.quoteDepth == 0 {
		w.buf.WriteString(s)
		return
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if i > 0 {
			w.buf.WriteByte('\n')
		}
		w.writeQuotePrefix()
		w.buf.WriteString(line)
	}
}

func (w *walker) ensureNewline() {
	s := w.buf.String()
	if len(s) > 0 && s[len(s)-1] != '\n' {
		w.buf.WriteByte('\n')
	}
}

func (w *walker) ensureBlankLine() {
	s := w.buf.String()
	if len(s) == 0 {
		return
	}
	if strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		w.buf.WriteByte('\n')
		return
	}
	w.buf.WriteString("\n\n")
}

func (w *walker) resolveURL(raw string) string {
	if w.baseURL == nil || strings.HasPrefix(raw, "#") || strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") {
		return raw
	}
	rel, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return w.baseURL.ResolveReference(rel).String()
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func codeLanguage(pre *html.Node) string {
	for c := pre.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.DataAtom == atom.Code {
			for _, cls := range strings.Fields(attr(c, "class")) {
				if lang, ok := strings.CutPrefix(cls, "language-"); ok {
					return lang
				}
				if lang, ok := strings.CutPrefix(cls, "lang-"); ok {
					return lang
				}
			}
		}
	}
	return ""
}

func inlineCodeFence(s string) string {
	maxRun, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", maxRun+1)
}

func codeBlockFence(s string) string {
	maxRun, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	if maxRun < 3 {
		return "```"
	}
	return strings.Repeat("`", maxRun+1)
}

func collapseSpaces(s string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

func collapseBlockSpacing(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, " ")
}

func normalizeOutput(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if !strings.HasSuffix(l, "  ") {
			lines[i] = strings.TrimRight(l, " \t")
		}
	}
	joined := strings.Join(lines, "\n")
	for strings.Contains(joined, "\n\n\n") {
		joined = strings.ReplaceAll(joined, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(joined)
}
