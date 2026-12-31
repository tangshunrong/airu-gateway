// Command docsite builds a dependency-free static documentation site with
// client-side full-text search from the repository Markdown sources.
package main

import (
	"flag"
	"fmt"
	"os"
	stdpath "path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type page struct {
	Title   string
	URL     string
	Lang    string
	Section string
	Source  string
	HTML    string
	Text    string
}

func esc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = slugRe.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// outputPathForSource maps a repository Markdown source to its generated HTML path.
func outputPathForSource(srcPath string) string {
	switch srcPath {
	case "README.md", "README.en.md":
		return "index.html"
	case "README.zh.md":
		return "zh.html"
	case "SECURITY.md", "SECURITY.en.md":
		return "security.html"
	case "SECURITY.zh.md":
		return "security.zh.html"
	case "CHANGELOG.md":
		return "changelog.html"
	case "CONTRIBUTING.md":
		return "contributing.html"
	case "SUPPORT.md":
		return "support.html"
	case "CODE_OF_CONDUCT.md":
		return "code-of-conduct.html"
	}
	if strings.HasSuffix(srcPath, ".md") {
		return strings.TrimSuffix(srcPath, ".md") + ".html"
	}
	return srcPath
}

// relURL returns a relative URL from the directory containing fromFile to to.
func relURL(fromFile, to string) string {
	fromDir := stdpath.Dir(fromFile)
	var fromParts []string
	if fromDir != "." && fromDir != "/" && fromDir != "" {
		fromParts = strings.Split(strings.Trim(fromDir, "/"), "/")
	}
	toParts := strings.Split(strings.Trim(to, "/"), "/")
	i := 0
	for i < len(fromParts) && i < len(toParts) && fromParts[i] == toParts[i] {
		i++
	}
	var parts []string
	for j := i; j < len(fromParts); j++ {
		parts = append(parts, "..")
	}
	parts = append(parts, toParts[i:]...)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "/")
}

// docURLForTarget resolves a local Markdown link to its generated page URL
// relative to the current source page; ok=false means the target is not part
// of the generated documentation site.
func docURLForTarget(resolved string) (string, bool) {
	if out, ok := map[string]string{
		"README.md": "index.html", "README.en.md": "index.html", "README.zh.md": "zh.html",
		"SECURITY.md": "security.html", "SECURITY.en.md": "security.html", "SECURITY.zh.md": "security.zh.html",
		"CHANGELOG.md": "changelog.html", "CONTRIBUTING.md": "contributing.html",
		"SUPPORT.md": "support.html", "CODE_OF_CONDUCT.md": "code-of-conduct.html",
	}[resolved]; ok {
		return out, true
	}
	if strings.HasPrefix(resolved, "docs/") && strings.HasSuffix(resolved, ".md") {
		return strings.TrimSuffix(resolved, ".md") + ".html", true
	}
	return "", false
}

func rewriteURL(u string, lang string, repoBase string, srcPath string) string {
	if u == "" || strings.HasPrefix(u, "#") || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "mailto:") {
		return u
	}
	anchor := ""
	if i := strings.Index(u, "#"); i >= 0 {
		anchor = u[i:]
		u = u[:i]
	}
	if u == "" {
		return anchor
	}
	// Local images and other static assets keep their relative path; the
	// generator copies docs assets alongside the generated pages.
	lower := strings.ToLower(u)
	if strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".svg") || strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".gif") || strings.HasSuffix(lower, ".webp") {
		return u + anchor
	}
	resolved := stdpath.Clean(stdpath.Join(stdpath.Dir(srcPath), u))
	resolved = strings.TrimPrefix(resolved, "../")
	if strings.HasSuffix(strings.ToLower(resolved), ".md") {
		if target, ok := docURLForTarget(resolved); ok {
			return relURL(outputPathForSource(srcPath), target) + anchor
		}
	}
	// Non-documentation repository files (configs, deploy, scripts, ...) link
	// to the repository host.
	return strings.TrimSuffix(repoBase, "/") + "/" + resolved + anchor
}
func inline(s string, lang, repoBase, srcPath string) string {
	// protect inline code spans first
	var codes []string
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '`' {
			j := strings.IndexByte(s[i+1:], '`')
			if j >= 0 {
				idx := len(codes)
				codes = append(codes, s[i+1:i+1+j])
				b.WriteString(fmt.Sprintf("\x00CODE%d\x00", idx))
				i += j + 2
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	out := esc(b.String())
	// images first
	imgRe := regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	out = imgRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := imgRe.FindStringSubmatch(m)
		alt, u := sub[1], sub[2]
		u = strings.ReplaceAll(u, "&amp;", "&")
		return `<img src="` + esc(rewriteURL(u, lang, repoBase, srcPath)) + `" alt="` + alt + `" loading="lazy">`
	})
	linkRe := regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	out = linkRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := linkRe.FindStringSubmatch(m)
		text, u := sub[1], sub[2]
		u = strings.ReplaceAll(u, "&amp;", "&")
		return `<a href="` + esc(rewriteURL(u, lang, repoBase, srcPath)) + `">` + text + `</a>`
	})
	out = regexp.MustCompile(`\*\*([^*]+)\*\*`).ReplaceAllString(out, `<strong>$1</strong>`)
	out = regexp.MustCompile(`\*([^*\n]+)\*`).ReplaceAllString(out, `<em>$1</em>`)
	out = regexp.MustCompile(`~~([^~]+)~~`).ReplaceAllString(out, `<del>$1</del>`)
	// restore code placeholders
	for i, c := range codes {
		out = strings.ReplaceAll(out, fmt.Sprintf("\x00CODE%d\x00", i), `<code>`+esc(c)+`</code>`)
	}
	return out
}

func stripMarkdown(s string) string {
	s = regexp.MustCompile("`[^`]*`").ReplaceAllString(s, " ")
	s = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`).ReplaceAllString(s, "$1")
	s = strings.NewReplacer("#", " ", "*", " ", "_", " ", ">", " ", "|", " ", "`", " ").Replace(s)
	s = regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func isTableSep(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.Contains(t, "-") || !strings.Contains(t, "|") {
		return false
	}
	for _, r := range t {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func splitTableRow(line string) []string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "|")
	t = strings.TrimSuffix(t, "|")
	parts := strings.Split(t, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func renderMarkdown(md string, lang, repoBase, srcPath string) (string, string, []string) {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out strings.Builder
	var textParts []string
	headings := []string{}
	i := 0
	for i < len(lines) {
		line := lines[i]
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			langName := strings.TrimSpace(strings.TrimPrefix(trim, "```"))
			i++
			var code []string
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
				code = append(code, lines[i])
				i++
			}
			if i < len(lines) {
				i++
			}
			cls := ""
			if langName != "" {
				cls = ` class="language-` + esc(langName) + `"`
			}
			out.WriteString("<pre><code" + cls + ">" + esc(strings.Join(code, "\n")) + "</code></pre>\n")
			textParts = append(textParts, strings.Join(code, " "))
			continue
		}
		if trim == "" {
			i++
			continue
		}
		if strings.HasPrefix(trim, "#") {
			level := 0
			for level < len(trim) && trim[level] == '#' {
				level++
			}
			if level >= 1 && level <= 6 && (level == len(trim) || trim[level] == ' ') {
				title := strings.TrimSpace(trim[level:])
				plain := stripMarkdown(title)
				id := slugify(plain)
				if level > 1 && id != "" {
					headings = append(headings, plain)
				}
				out.WriteString(fmt.Sprintf(`<h%d id="%s">%s</h%d>`+"\n", level, esc(id), inline(title, lang, repoBase, srcPath), level))
				textParts = append(textParts, plain)
				i++
				continue
			}
		}
		if trim == "---" || trim == "***" {
			out.WriteString("<hr>\n")
			i++
			continue
		}
		if strings.HasPrefix(trim, ">") {
			var q []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				q = append(q, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
				i++
			}
			joined := strings.Join(q, " ")
			out.WriteString("<blockquote><p>" + inline(joined, lang, repoBase, srcPath) + "</p></blockquote>\n")
			textParts = append(textParts, stripMarkdown(joined))
			continue
		}
		// tables: header line followed by separator
		if strings.Contains(trim, "|") && i+1 < len(lines) && isTableSep(lines[i+1]) {
			header := splitTableRow(trim)
			i += 2
			var rows [][]string
			for i < len(lines) && strings.Contains(lines[i], "|") && strings.TrimSpace(lines[i]) != "" {
				rows = append(rows, splitTableRow(lines[i]))
				i++
			}
			out.WriteString(`<div class="table-wrap"><table><thead><tr>`)
			for _, h := range header {
				out.WriteString("<th>" + inline(h, lang, repoBase, srcPath) + "</th>")
			}
			out.WriteString("</tr></thead><tbody>")
			for _, r := range rows {
				out.WriteString("<tr>")
				for j := range header {
					cell := ""
					if j < len(r) {
						cell = r[j]
					}
					out.WriteString("<td>" + inline(cell, lang, repoBase, srcPath) + "</td>")
					textParts = append(textParts, stripMarkdown(cell))
				}
				out.WriteString("</tr>")
			}
			out.WriteString("</tbody></table></div>\n")
			continue
		}
		// lists
		if strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* ") || strings.HasPrefix(trim, "+ ") || regexp.MustCompile(`^\d+\.\s`).MatchString(trim) {
			ordered := regexp.MustCompile(`^\d+\.\s`).MatchString(trim)
			tag := "ul"
			if ordered {
				tag = "ol"
			}
			out.WriteString("<" + tag + ">")
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				matched := strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ")
				if ordered {
					matched = regexp.MustCompile(`^\d+\.\s`).MatchString(t)
				}
				if !matched {
					break
				}
				var item string
				if ordered {
					item = regexp.MustCompile(`^\d+\.\s+`).ReplaceAllString(t, "")
				} else {
					item = strings.TrimSpace(t[2:])
				}
				out.WriteString("<li>" + inline(item, lang, repoBase, srcPath) + "</li>")
				textParts = append(textParts, stripMarkdown(item))
				i++
				if i < len(lines) && strings.HasPrefix(lines[i], "  ") && strings.TrimSpace(lines[i]) != "" && !strings.HasPrefix(strings.TrimSpace(lines[i]), "- ") && !strings.HasPrefix(strings.TrimSpace(lines[i]), "* ") {
					out.WriteString("<li class=\"sub\"><small>" + inline(strings.TrimSpace(lines[i]), lang, repoBase, srcPath) + "</small></li>")
					textParts = append(textParts, stripMarkdown(strings.TrimSpace(lines[i])))
					i++
				}
			}
			out.WriteString("</" + tag + ">\n")
			continue
		}
		// paragraph
		var p []string
		for i < len(lines) {
			t := strings.TrimSpace(lines[i])
			if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") || strings.HasPrefix(t, ">") || strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || regexp.MustCompile(`^\d+\.\s`).MatchString(t) || (strings.Contains(t, "|") && i+1 < len(lines) && isTableSep(lines[i+1])) {
				break
			}
			p = append(p, t)
			i++
		}
		if len(p) > 0 {
			joined := strings.Join(p, " ")
			out.WriteString("<p>" + inline(joined, lang, repoBase, srcPath) + "</p>\n")
			textParts = append(textParts, stripMarkdown(joined))
		} else {
			i++
		}
	}
	return out.String(), strings.Join(textParts, " "), headings
}

func pageTitle(md, fallback string) string {
	for _, l := range strings.Split(md, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "# ") {
			return stripMarkdown(strings.TrimPrefix(t, "# "))
		}
	}
	return fallback
}

const siteCSS = `:root{color-scheme:light dark;--bg:#f5f7fa;--panel:#fff;--ink:#172033;--muted:#5b6475;--border:#dde3ec;--accent:#2563eb;--code:#eef2f7}
@media(prefers-color-scheme:dark){:root{--bg:#0f141c;--panel:#161d28;--ink:#e8edf5;--muted:#9aa6b8;--border:#2a3444;--accent:#6ea8fe;--code:#0b1017}}
*{box-sizing:border-box}html,body{margin:0;padding:0}body{font:15px/1.65 system-ui,-apple-system,"Segoe UI",sans-serif;background:var(--bg);color:var(--ink)}
a{color:var(--accent);text-decoration:none}a:hover{text-decoration:underline}
.shell{display:grid;grid-template-columns:250px minmax(0,1fr);min-height:100vh}
.side{position:sticky;top:0;height:100vh;overflow:auto;background:var(--panel);border-right:1px solid var(--border);padding:18px 14px}
.brand{font-weight:800;font-size:18px;margin-bottom:4px}.sub{font-size:12px;color:var(--muted);margin-bottom:16px}
.nav a{display:block;padding:6px 9px;border-radius:7px;color:var(--ink);font-size:13.5px}.nav a:hover{background:var(--code);text-decoration:none}.nav h4{margin:14px 4px 4px;font-size:11px;text-transform:uppercase;letter-spacing:.08em;color:var(--muted)}
.main{min-width:0;padding:18px 30px 60px;max-width:1120px}
.top{display:flex;gap:10px;align-items:center;margin-bottom:16px;flex-wrap:wrap}
.search{flex:1;min-width:220px;padding:9px 12px;border:1px solid var(--border);border-radius:9px;background:var(--panel);color:var(--ink);font:inherit}
.linkbtn{font-size:13px;color:var(--muted)}
#results{display:none;background:var(--panel);border:1px solid var(--border);border-radius:10px;padding:8px;margin-bottom:14px}
#results a{display:block;padding:7px 9px;border-radius:7px;color:var(--ink)}#results a:hover{background:var(--code);text-decoration:none}
#results .snippet{display:block;font-size:12px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
#results .lang{font-size:11px;color:var(--muted);margin-left:6px}
article{background:var(--panel);border:1px solid var(--border);border-radius:14px;padding:26px 30px;overflow-wrap:anywhere}
article h1{margin-top:0;font-size:30px;line-height:1.25}article h2{margin-top:28px;border-bottom:1px solid var(--border);padding-bottom:6px}article h3{margin-top:22px}
article img{max-width:100%;height:auto;border-radius:8px;border:1px solid var(--border)}
article code{background:var(--code);padding:1px 5px;border-radius:5px;font:13px ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
article pre{background:var(--code);padding:13px 15px;border-radius:9px;overflow:auto;font-size:12.5px;line-height:1.55}
article pre code{background:none;padding:0}
article blockquote{margin:14px 0;padding:8px 14px;border-left:4px solid var(--accent);background:var(--code);border-radius:0 8px 8px 0}
article table{border-collapse:collapse;width:100%;font-size:13px;margin:12px 0}
article th,article td{border:1px solid var(--border);padding:6px 8px;text-align:left;vertical-align:top}
article th{background:var(--code)}
.table-wrap{overflow-x:auto}
article li.sub{list-style:none;color:var(--muted);margin-left:-18px}
@media(max-width:860px){.shell{display:block}.side{position:static;height:auto;border-right:0;border-bottom:1px solid var(--border)}.main{padding:14px}.nav{display:flex;gap:6px;flex-wrap:wrap}.nav h4{display:none}.nav a{background:var(--code)}article{padding:18px}}`

const siteJS = `(function(){
  var input=document.getElementById('docs-search');
  var box=document.getElementById('results');
  var idx=(document.getElementById('search-index')||{}).textContent||'[]';
  var data=[]; try{data=JSON.parse(idx);}catch(e){}
  if(!input)return;
  function render(q){
    q=q.trim().toLowerCase();
    if(!q){box.style.display='none';box.innerHTML='';return;}
    var hits=[];
    for(var i=0;i<data.length;i++){
      var p=data[i]; var hay=(p.title+' '+p.section+' '+p.text).toLowerCase();
      var pos=hay.indexOf(q);
      if(pos>=0){
        var start=Math.max(0,pos-40);
        var snip=(p.title+' — '+p.text).slice(start,start+160);
        hits.push({p:p,snip:snip,score:(p.title.toLowerCase().indexOf(q)>=0?0:1)});
      }
    }
    hits.sort(function(a,b){return a.score-b.score;});
    if(!hits.length){box.style.display='block';box.innerHTML='<div style="padding:8px;color:var(--muted)">No results</div>';return;}
    box.style.display='block';
    box.innerHTML=hits.slice(0,20).map(function(h){
      return '<a href="'+h.p.url+'">'+esc(h.p.title)+'<span class="lang">'+esc(h.p.lang)+'</span><span class="snippet">'+esc(h.snip)+'</span></a>';
    }).join('');
  }
  function esc(s){return String(s).replace(/[&<>"]/g,function(c){return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c];});}
  input.addEventListener('input',function(){render(input.value);});
  document.addEventListener('keydown',function(ev){if(ev.key==='/'&&document.activeElement!==input&&!/INPUT|TEXTAREA|SELECT/.test((document.activeElement||{}).tagName||'')){ev.preventDefault();input.focus();}});
})();`

func layout(title, bodyHTML, navHTML, relRoot string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + esc(title) + ` · Airu Docs</title><style>` + siteCSS + `</style></head><body><div class="shell"><aside class="side"><div class="brand">Airu</div><div class="sub">Documentation · English / 简体中文</div>` + navHTML + `</aside><div class="main"><div class="top"><input class="search" id="docs-search" type="search" placeholder="Search docs…  (/ to focus)" aria-label="Search documentation"><a class="linkbtn" href="` + relRoot + `index.html">English</a><a class="linkbtn" href="` + relRoot + `zh.html">简体中文</a></div><div id="results"></div><article>` + bodyHTML + `</article></div></div><script id="search-index" type="application/json">` + `SEARCH_INDEX_PLACEHOLDER` + `</script><script>` + siteJS + `</script></body></html>`
}

func main() {
	outDir := flag.String("out", "site", "output directory")
	repoBase := flag.String("repo-base", "https://github.com/tangshunrong/airu-gateway/blob/main", "base URL for non-doc repository links")
	flag.Parse()
	type src struct {
		path, url, lang, section, title string
	}
	sources := []src{
		{"README.md", "index.html", "en", "Overview", "Airu"},
		{"README.zh.md", "zh.html", "zh", "概览", "Airu"},
		{"docs/QUICKSTART.md", "docs/QUICKSTART.html", "en", "Getting started", "Quick Start"},
		{"docs/zh/QUICKSTART.md", "docs/zh/QUICKSTART.html", "zh", "快速开始", "快速开始"},
		{"docs/DEMO.md", "docs/DEMO.html", "en", "Getting started", "Local Demo"},
		{"docs/zh/DEMO.md", "docs/zh/DEMO.html", "zh", "快速开始", "本地演示"},
		{"docs/USER_GUIDE.md", "docs/USER_GUIDE.html", "en", "Guides", "User Guide"},
		{"docs/zh/USER_GUIDE.md", "docs/zh/USER_GUIDE.html", "zh", "指南", "用户手册"},
		{"docs/ARCHITECTURE.md", "docs/ARCHITECTURE.html", "en", "Guides", "Architecture"},
		{"docs/zh/ARCHITECTURE.md", "docs/zh/ARCHITECTURE.html", "zh", "指南", "架构详解"},
		{"docs/CONFIGURATION.md", "docs/CONFIGURATION.html", "en", "Guides", "Configuration"},
		{"docs/zh/CONFIGURATION.md", "docs/zh/CONFIGURATION.html", "zh", "指南", "配置参考"},
		{"docs/CONFIG_MIGRATION.md", "docs/CONFIG_MIGRATION.html", "en", "Guides", "Config Migration"},
		{"docs/zh/CONFIG_MIGRATION.md", "docs/zh/CONFIG_MIGRATION.html", "zh", "指南", "配置迁移"},
		{"docs/API.md", "docs/API.html", "en", "Reference", "HTTP API"},
		{"docs/zh/API.md", "docs/zh/API.html", "zh", "参考", "HTTP API"},
		{"docs/DEPLOYMENT.md", "docs/DEPLOYMENT.html", "en", "Operations", "Deployment"},
		{"docs/zh/DEPLOYMENT.md", "docs/zh/DEPLOYMENT.html", "zh", "运维", "部署指南"},
		{"docs/HA.md", "docs/HA.html", "en", "Operations", "HA Cluster"},
		{"docs/zh/HA.md", "docs/zh/HA.html", "zh", "运维", "HA 集群"},
		{"docs/OBSERVABILITY.md", "docs/OBSERVABILITY.html", "en", "Operations", "Observability"},
		{"docs/zh/OBSERVABILITY.md", "docs/zh/OBSERVABILITY.html", "zh", "运维", "可观测性"},
		{"docs/BENCHMARK.md", "docs/BENCHMARK.html", "en", "Operations", "Benchmark"},
		{"docs/zh/BENCHMARK.md", "docs/zh/BENCHMARK.html", "zh", "运维", "压测与性能"},
		{"SECURITY.md", "security.html", "en", "Community", "Security Policy"},
		{"SECURITY.zh.md", "security.zh.html", "zh", "社区", "安全策略"},
		{"CHANGELOG.md", "changelog.html", "en", "Community", "Changelog"},
		{"CONTRIBUTING.md", "contributing.html", "en", "Community", "Contributing"},
		{"SUPPORT.md", "support.html", "en", "Community", "Support"},
		{"CODE_OF_CONDUCT.md", "code-of-conduct.html", "en", "Community", "Code of Conduct"},
	}
	var pages []page
	for _, s := range sources {
		data, err := os.ReadFile(s.path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skip %s: %v\n", s.path, err)
			continue
		}
		md := string(data)
		body, text, _ := renderMarkdown(md, s.lang, *repoBase, s.path)
		title := s.title
		if title == "" {
			title = pageTitle(md, s.path)
		}
		pages = append(pages, page{Title: title, URL: s.url, Lang: s.lang, Section: s.section, Source: s.path, HTML: body, Text: text})
	}
	type idxItem struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Lang    string `json:"lang"`
		Section string `json:"section"`
		Text    string `json:"text"`
	}
	var idx []idxItem
	for _, p := range pages {
		t := p.Text
		if len(t) > 12000 {
			t = t[:12000]
		}
		idx = append(idx, idxItem{Title: p.Title, URL: p.URL, Lang: p.Lang, Section: p.Section, Text: t})
	}
	// Sort the sidebar: English first, then sections in reading order; keep the
	// source order within each section so new guides appear where expected.
	sectionOrder := map[string]int{
		"Overview": 0, "概览": 0,
		"Getting started": 1, "快速开始": 1,
		"Guides": 2, "指南": 2,
		"Reference": 3, "参考": 3,
		"Operations": 4, "运维": 4,
		"Community": 5, "社区": 5,
	}
	sort.SliceStable(pages, func(i, j int) bool {
		if pages[i].Lang != pages[j].Lang {
			return pages[i].Lang == "en"
		}
		oi, oj := sectionOrder[pages[i].Section], sectionOrder[pages[j].Section]
		if oi != oj {
			return oi < oj
		}
		return false
	})
	indexJSON := func() string {
		var sb strings.Builder
		sb.WriteString("[")
		for i, it := range idx {
			if i > 0 {
				sb.WriteString(",")
			}
			// manually escape JSON strings without pulling extra encoding deps? encoding/json is available
			sb.WriteString(jsonString(it.Title) + `,` + jsonString(it.URL) + `,` + jsonString(it.Lang) + `,` + jsonString(it.Section) + `,` + jsonString(it.Text))
		}
		sb.WriteString("]")
		// compact to array-of-arrays for smaller index? keep object shape expected by JS: transform not needed; simpler encode manually as objects
		return sb.String()
	}
	_ = indexJSON
	// build index JSON using standard encoding/json
	var ib strings.Builder
	ib.WriteString("[")
	for i, it := range idx {
		if i > 0 {
			ib.WriteString(",")
		}
		ib.WriteString(`{"title":` + jsonString(it.Title) + `,"url":` + jsonString(it.URL) + `,"lang":` + jsonString(it.Lang) + `,"section":` + jsonString(it.Section) + `,"text":` + jsonString(it.Text) + `}`)
	}
	ib.WriteString("]")
	indexStr := strings.ReplaceAll(ib.String(), "</script", "<\\/script")

	_ = os.RemoveAll(*outDir)
	_ = os.MkdirAll(filepath.Join(*outDir, "docs", "zh"), 0o755)
	// copy assets
	for _, pat := range []string{"docs/architecture.png", "docs/architecture.svg", "docs/zh/architecture.png", "docs/zh/architecture.svg"} {
		if b, err := os.ReadFile(pat); err == nil {
			_ = os.WriteFile(filepath.Join(*outDir, pat), b, 0o644)
		}
	}
	if matches, _ := filepath.Glob("docs/screenshots/*"); len(matches) > 0 {
		_ = os.MkdirAll(filepath.Join(*outDir, "docs", "screenshots"), 0o755)
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && !st.IsDir() {
				if b, err := os.ReadFile(m); err == nil {
					_ = os.WriteFile(filepath.Join(*outDir, "docs", "screenshots", filepath.Base(m)), b, 0o644)
				}
			}
		}
	}
	// build nav
	var nav strings.Builder
	nav.WriteString(`<nav class="nav">`)
	lastLang := ""
	lastSec := ""
	for _, p := range pages {
		if p.Lang != lastLang {
			lastLang = p.Lang
			nav.WriteString(`<h4>` + map[string]string{"en": "English", "zh": "简体中文"}[p.Lang] + `</h4>`)
			lastSec = ""
		}
		if p.Section != lastSec {
			lastSec = p.Section
			nav.WriteString(`<h4>` + esc(p.Section) + `</h4>`)
		}
		nav.WriteString(`<a href="__ROOT__` + p.URL + `">` + esc(p.Title) + `</a>`)
	}
	nav.WriteString(`</nav>`)
	for _, p := range pages {
		depth := strings.Count(p.URL, "/")
		relRoot := strings.Repeat("../", depth)
		full := strings.ReplaceAll(layout(p.Title, p.HTML, nav.String(), relRoot), "SEARCH_INDEX_PLACEHOLDER", indexStr)
		full = strings.ReplaceAll(full, "__ROOT__", relRoot)
		target := filepath.Join(*outDir, filepath.FromSlash(p.URL))
		_ = os.MkdirAll(filepath.Dir(target), 0o755)
		if err := os.WriteFile(target, []byte(full), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", target, err)
			os.Exit(1)
		}
	}
	fmt.Printf("docs site built: %d pages -> %s (search index %d chars)\n", len(pages), *outDir, len(indexStr))
}

func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
