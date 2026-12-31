package main

import (
	"strings"
	"testing"
)

func TestRenderMarkdownAndSearchIndexHelpers(t *testing.T) {
	md := "# Title\n\n## Sub\n\nHello **world** with `code` and [API](docs/API.md).\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\n```bash\necho hi\n```\n"
	html, text, headings := renderMarkdown(md, "en", "https://example.com/repo", "README.md")
	if !strings.Contains(html, "<h1") || !strings.Contains(html, "<strong>world</strong>") || !strings.Contains(html, "<table>") || !strings.Contains(html, "<pre><code") {
		t.Fatalf("markdown render incomplete: %s", html)
	}
	if !strings.Contains(html, "docs/API.html") {
		t.Fatalf("markdown link not rewritten: %s", html)
	}
	if !strings.Contains(text, "Hello world") || len(headings) == 0 {
		t.Fatalf("text/headings wrong: %q %+v", text, headings)
	}
	if got := rewriteURL("../configs/minimal.json", "en", "https://example.com/repo", "docs/CONFIGURATION.md"); got != "https://example.com/repo/configs/minimal.json" {
		t.Fatalf("repo relative link wrong: %s", got)
	}
	if got := jsonString("a\"b\\c\n"); got != `"a\"b\\c\n"` {
		t.Fatalf("jsonString wrong: %s", got)
	}
	for _, tc := range []struct{ link, src, want string }{
		{"../SECURITY.md", "docs/USER_GUIDE.md", "../security.html"},
		{"../../SECURITY.zh.md", "docs/zh/USER_GUIDE.md", "../../security.zh.html"},
		{"../README.md", "docs/QUICKSTART.md", "../index.html"},
		{"zh/QUICKSTART.md", "docs/README.md", "zh/QUICKSTART.html"},
	} {
		if got := rewriteURL(tc.link, "en", "https://example.com/repo", tc.src); got != tc.want {
			t.Fatalf("rewriteURL(%q, %q) = %q, want %q", tc.link, tc.src, got, tc.want)
		}
	}
}
