package render

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"html"
	"strings"

	"github.com/gtindo/task-view/internal/engine"
)

//go:embed assets/index.html assets/app.css assets/app.js assets/vendor/cytoscape.min.js assets/vendor/elk.bundled.js assets/vendor/cytoscape-elk.js assets/vendor/mermaid-12.1.0.min.js.gz
var assets embed.FS

// mermaidAsset is the diagram library, vendored compressed: it is several
// times the size of the rest of the page and most pages never load it.
const mermaidAsset = "vendor/mermaid-12.1.0.min.js.gz"

// MermaidPath is where a server serves MermaidGzip. It carries the library's
// version, so a browser can cache it for good.
const MermaidPath = "/assets/mermaid-12.1.0.min.js"

// MermaidGzip returns the diagram library as gzip-compressed JavaScript, for
// a server to send when a page draws its first diagram.
func MermaidGzip() []byte {
	return []byte(asset(mermaidAsset))
}

// asset panics on a missing file: assets are embedded at build time, so a
// failed read is a programming error, not a runtime condition.
func asset(name string) string {
	content, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err)
	}

	return string(content)
}

// script makes JavaScript safe to inline in a <script> element.
func script(js string) string {
	return strings.ReplaceAll(js, "</script", `<\/script`)
}

// Page renders the pages and Explorer files of one finished engine run. It
// keeps one highlight cache for all of them, since the Explorer reopens the
// files the page already showed.
type Page struct {
	builder *builder
	version string
}

// NewPage prepares the page of run; version is the task-view version
// recorded in the page data. Nothing is read or highlighted until HTML or
// File is called.
func NewPage(run *engine.Engine, version string) *Page {
	return &Page{
		builder: &builder{
			run:            run,
			highlightCache: map[string][]string{},
			excerpts:       map[string]*excerpt{},
		},
		version: version,
	}
}

// HTML renders the self-contained review page for a finished engine run.
// version is the task-view version recorded in the page data.
func HTML(run *engine.Engine, version string) ([]byte, error) {
	return NewPage(run, version).HTML(nil)
}

// HTML renders the review page. With served nil it is the static page of
// open, which embeds its Explorer files; a served page embeds none and
// fetches each file from its server when the Explorer opens it.
func (p *Page) HTML(served *Served) ([]byte, error) {
	data := p.builder.build(p.version)
	data.Served = served

	dataJSON, err := encodeScriptJSON(data)
	if err != nil {
		return nil, err
	}

	// The Explorer's files go in their own block, parsed only when the tab
	// first opens, so they never slow the first view.
	explorerJSON, mermaidBase64 := "null", ""
	if served == nil {
		files := p.builder.staticExplorerFiles()

		explorerJSON, err = encodeScriptJSON(files)
		if err != nil {
			return nil, err
		}

		// The library more than doubles a small page, so only a page with a
		// diagram to draw carries it.
		if hasDiagram(files) {
			mermaidBase64 = base64.StdEncoding.EncodeToString(MermaidGzip())
		}
	}

	title := "Change review"
	if len(data.Repos) > 0 {
		var ids []string
		for _, repo := range data.Repos {
			ids = append(ids, repo.ID)
		}

		title += " · " + strings.Join(ids, ", ")
	}

	// The ";" between bundles keeps one bundle's unterminated last statement
	// from running into the next.
	vendor := script(asset("vendor/cytoscape.min.js")) + "\n;\n" +
		script(asset("vendor/elk.bundled.js")) + "\n;\n" +
		script(asset("vendor/cytoscape-elk.js"))

	// One pass over the template: the data may itself hold a placeholder (a
	// review of this very file does), which must stay as written.
	page := strings.NewReplacer(
		"{{TITLE}}", html.EscapeString(title),
		"{{CSS}}", asset("app.css"),
		"{{DATA}}", dataJSON,
		"{{EXPLORER}}", explorerJSON,
		"{{MERMAID}}", mermaidBase64,
		"{{VENDOR}}", vendor,
		"{{APP}}", script(asset("app.js")),
	).Replace(asset("index.html"))

	return []byte(page), nil
}

// hasDiagram reports whether any file's preview holds a Mermaid diagram.
func hasDiagram(files map[string]*ExplorerFile) bool {
	for _, file := range files {
		if strings.Contains(file.Preview, diagramOpenTag) {
			return true
		}
	}

	return false
}

// File builds one Explorer file for a server, read and highlighted only now
// that the page asks for it.
func (p *Page) File(repoID, path string) (*ExplorerFile, error) {
	return p.builder.explorerFile(repoID, path, ServedExplorerRows)
}

// Tree lists one repo's files for a served Explorer.
func (p *Page) Tree(repoID string) (*ExplorerTree, error) {
	repoState := p.builder.run.Repo(repoID)
	if repoState == nil || !repoState.OK {
		return nil, ErrNoFile
	}

	paths, err := repoState.Paths()
	if err != nil {
		return nil, err
	}

	return &ExplorerTree{
		Repo:    repoID,
		Paths:   paths,
		Changed: changedPaths(repoState),
	}, nil
}

// encodeScriptJSON encodes value for a <script type="application/json">
// block; HTML escaping keeps "</script" in the data from closing it.
func encodeScriptJSON(value any) (string, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(true)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}

	return buf.String(), nil
}

// Report renders the page a server shows for a review it cannot draw views
// for (exit 2 or 3): the text report, as validate prints it, and links to
// the server's other reviews.
func Report(name, report string, served *Served) []byte {
	var page strings.Builder
	page.WriteString("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\">")
	page.WriteString("<meta name=\"color-scheme\" content=\"light dark\">")
	page.WriteString("<title>" + html.EscapeString(name) + " · no views</title>")
	page.WriteString("<style>body{font:14px/1.5 system-ui,sans-serif;margin:2rem;max-width:72rem}" +
		"pre{white-space:pre-wrap;padding:1rem;border:1px solid #8884;border-radius:6px}</style></head><body>")
	page.WriteString("<h1>" + html.EscapeString(name) + "</h1>")
	page.WriteString("<p>This review fails the schema or the environment checks, so no views are drawn. " +
		"Fix the errors below, then reload.</p>")
	page.WriteString("<pre>" + html.EscapeString(report) + "</pre>")

	if served != nil && len(served.Reviews) > 1 {
		page.WriteString("<h2>Other reviews</h2><ul>")
		for _, entry := range served.Reviews {
			page.WriteString("<li><a href=\"" + html.EscapeString(entry.URL) + "\">" + html.EscapeString(entry.Name) + "</a></li>")
		}

		page.WriteString("</ul>")
	}

	page.WriteString("</body></html>\n")

	return []byte(page.String())
}

// Served describes the server a page came from: the run that drew it and
// the reviews the server holds, for the review picker.
type Served struct {
	// RunID names the run that drew the page; Explorer requests carry it so
	// a file is never read for a newer run than the page shows.
	RunID string `json:"runId"`
	// Current is the name of the review the page shows.
	Current string `json:"current"`
	// MermaidURL is where the page loads the diagram library from.
	MermaidURL string `json:"mermaidUrl"`
	// Reviews lists the server's reviews, newest first.
	Reviews []ServedReview `json:"reviews"`
}

// ServedReview is one entry of the review picker.
type ServedReview struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Summary string `json:"summary"`
	// Modified is the review file's modification time, RFC 3339.
	Modified string `json:"modified"`
	// ExitCode is the exit code of the review's last check on this server,
	// or nil when it has not been checked yet.
	ExitCode *int `json:"exitCode"`
}
