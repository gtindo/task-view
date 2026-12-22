package render

import (
	"strings"
	"testing"
)

func preview(t *testing.T, source string) string {
	t.Helper()

	html, err := markdownPreview(strings.Split(source, "\n"), "docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}

	return html
}

func TestMarkdownPreview(t *testing.T) {
	cases := []struct{ name, source, want string }{
		{"heading", "## Set *up*", `<h2 data-anchor="set-up">Set <em>up</em></h2>`},
		{"table", "| a |\n| --- |\n| b |", "<td>b</td>"},
		{"task list", "- [x] done", `type="checkbox"`},
		{"highlighted fence", "```go\nfunc main() {}\n```", `<pre class="md-code"><code><span class="tk">func</span>`},
		{"fence without language", "```\na < b\n```", `<pre class="md-code"><code>a &lt; b</code></pre>`},
		{"diagram", "```mermaid\nflowchart LR\n  a --> b\n```", diagramOpenTag + "flowchart LR\n  a --&gt; b</pre>"},
		{"diagram, short name", "```MMD\npie\n```", diagramOpenTag + "pie</pre>"},
		{"front matter", "---\nname: x\n---\n# Title", "<h1"},
		{"web link", "[a](https://x.test/?a=1&b=2)", `<a href="https://x.test/?a=1&amp;b=2" title="https://x.test/?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">a</a>`},
		{"mail link", "<me@x.test>", `<a href="mailto:me@x.test"`},
		{"heading link", "[a](#set-up)", `<a href="#" data-anchor-to="set-up">`},
		{"relative link", "[a](../src/a.go#L3)", `data-file="src/a.go" data-anchor-to="L3"`},
		{"link from the root", "[a](/README.md)", `data-file="README.md"`},
		{"image", "![The flow](flow.png)", `<span class="md-img" title="flow.png">The flow</span>`},
		{"raw formatting", `<kbd class="x">Esc</kbd>`, "<kbd>Esc</kbd>"},
		{"raw image", `<p align="center"><img src="https://x.test/a.png" alt="Logo"></p>`, `<p><span class="md-img" title="image">Logo</span></p>`},
		{"raw link", `<a href="a.md">x</a>`, `data-file="docs/a.md"`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := preview(t, testCase.source); !strings.Contains(got, testCase.want) {
				t.Errorf("got %s\nwant it to contain %s", got, testCase.want)
			}
		})
	}
}

// A repo's documents are untrusted: none may run a script, load a resource,
// or put its own ids and styles in the page.
func TestMarkdownPreviewIsInert(t *testing.T) {
	sources := []string{
		"<script>alert(1)</script>",
		"text <script>alert(1)</script> text",
		"<script>\nalert(1)\n\n</script>",
		"<SCRIPT src=//evil.test></SCRIPT>",
		"<style>body { display: none }</style>",
		`<img src=x onerror=alert(1)>`,
		`<img src="https://evil.test/a.png" onerror="alert(1)">`,
		`<b onclick="alert(1)" style="position:fixed" id="app">x</b>`,
		`<iframe src="https://evil.test"></iframe>`,
		`<svg onload="alert(1)"><use href="https://evil.test"/></svg>`,
		`<a href="javascript:alert(1)">x</a>`,
		"[x](javascript:alert(1))",
		"[x](JaVaScRiPt:alert(1))",
		"[x](javascript&#58;alert(1))",
		"[x](data:text/html,<script>alert(1)</script>)",
		"<javascript:alert(1)>",
		"![x](https://evil.test/a.png)",
		"# Title {#app}",
		"```mermaid\n</pre><script>alert(1)</script>\n```",
		"```\"><script>\n<script>alert(1)</script>\n```",
	}
	forbidden := []string{"<script", "<style", "<img", "<iframe", "<svg", "<b ", "src=", `href="j`, `href="d`, " id=", " onclick=", " onerror=\"", " style="}

	for _, source := range sources {
		html := preview(t, source)
		// Escaped text and tooltips may name anything; only markup counts.
		for _, tag := range htmlTagPattern.FindAllString(html, -1) {
			for _, bad := range forbidden {
				if strings.Contains(strings.ToLower(tag), bad) {
					t.Errorf("%q gives %s (%q)", source, tag, bad)
				}
			}
		}
	}
}

func TestLinksOutsideTheRepoLeadNowhere(t *testing.T) {
	for _, target := range []string{"../../secret.md", "//evil.test/a", "file:///etc/passwd", "ftp://x.test/a"} {
		if tag := linkOpenTag(target, "docs"); strings.Contains(tag, "href") || strings.Contains(tag, "data-file") {
			t.Errorf("%s: %s", target, tag)
		}
	}
}

func TestSplitFrontMatter(t *testing.T) {
	cases := []struct {
		name        string
		lines       []string
		front, body int
	}{
		{"none", []string{"# Title", "---", "text"}, 0, 3},
		{"closed", []string{"---", "name: x", "---", "# Title"}, 1, 1},
		{"empty", []string{"---", "---", "text"}, 0, 1},
		{"never closed", []string{"---", "text"}, 0, 2},
		{"empty file", nil, 0, 0},
	}
	for _, testCase := range cases {
		front, body := splitFrontMatter(testCase.lines)
		if len(front) != testCase.front || len(body) != testCase.body {
			t.Errorf("%s: %d front matter lines, %d body lines", testCase.name, len(front), len(body))
		}
	}
}

func TestIsMarkdown(t *testing.T) {
	for filePath, want := range map[string]bool{"README.md": true, "a/B.MARKDOWN": true, "a.mdx": false, "md": false, "a.go": false} {
		if isMarkdown(filePath) != want {
			t.Errorf("%s: got %v", filePath, !want)
		}
	}
}
