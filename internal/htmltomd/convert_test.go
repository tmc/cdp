package htmltomd

import "testing"

func TestConvert(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		html   string
		want   string
	}{
		{
			name: "headings and inline formatting",
			html: `<h1>Title</h1><p>Hello <strong>bold</strong>, <em>italic</em>, <del>strike</del>, and <code>fmt.Println()</code>.</p>`,
			want: "# Title\n\nHello **bold**, *italic*, ~~strike~~, and `fmt.Println()`.",
		},
		{
			name:   "links and images with domain resolution",
			domain: "example.com",
			html:   `<p>See <a href="/docs/guide">the guide</a> and <img src="/logo.png" alt="Logo">.</p>`,
			want:   "See [the guide](https://example.com/docs/guide) and ![Logo](https://example.com/logo.png).",
		},
		{
			name: "nested lists and task lists",
			html: `<ul><li>One<ul><li>Nested A</li><li>Nested B</li></ul></li><li><input type="checkbox" checked> Done</li><li><input type="checkbox"> Todo</li></ul>`,
			want: "- One\n  - Nested A\n  - Nested B\n- [x] Done\n- [ ] Todo",
		},
		{
			name: "ordered list and blockquote",
			html: `<ol start="3"><li>Third</li><li>Fourth</li></ol><blockquote><p>Quoted text here.</p></blockquote>`,
			want: "3. Third\n4. Fourth\n\n> Quoted text here.",
		},
		{
			name: "fenced code and script/style stripping",
			html: `<script>alert(1)</script><style>body{}</style><pre><code class="language-go">package main

func main() {}
</code></pre>`,
			want: "```go\npackage main\n\nfunc main() {}\n```",
		},
		{
			name: "gfm table with alignment and pipe escaping",
			html: `<table><thead><tr><th align="left">Name</th><th align="right">Bytes</th></tr></thead><tbody><tr><td>a.go</td><td>120</td></tr><tr><td>b|c.go</td><td>340</td></tr></tbody></table>`,
			want: "| Name | Bytes |\n| :--- | ---: |\n| a.go | 120 |\n| b\\|c.go | 340 |",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			var err error
			if tt.domain != "" {
				got, err = ConvertDomain(tt.html, tt.domain)
			} else {
				got, err = Convert(tt.html)
			}
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got:\n%s\n\nwant:\n%s", got, tt.want)
			}
		})
	}
}
