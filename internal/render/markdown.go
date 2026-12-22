package render

import (
	"bytes"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"

	"github.com/gtindo/task-view/internal/langs"
)

// diagramOpenTag opens a Mermaid fence in a preview. app.js replaces the
// element with the drawn diagram, and until then it shows the source. The
// tag cannot come from the document itself, whose own markup is escaped or
// loses its attributes, so finding it means the preview holds a diagram.
const diagramOpenTag = `<pre class="md-diagram">`

// previewRendererPriority places previewRenderer before goldmark's own HTML
// renderer, which runs at 1000.
const previewRendererPriority = 100

// frontMatterFence delimits YAML front matter, and only on the first line.
const frontMatterFence = "---"

var (
	markdownExtensions = []string{".md", ".markdown"}
	diagramLanguages   = []string{"mermaid", "mmd"}
	externalSchemes    = []string{"http", "https", "mailto"}
)

// formattingTags are the raw HTML tags a preview keeps, always without their
// attributes: none of them loads, runs or submits anything.
var formattingTags = strings.Fields(`b i em strong code kbd samp var sub sup s del ins mark small br hr p
	details summary blockquote pre ul ol li dl dt dd h1 h2 h3 h4 h5 h6 table thead tbody tr th td`)

var (
	htmlCommentPattern = regexp.MustCompile(`(?s)<!--.*?-->`)
	// Go regexps have no backreference, so each element with a dropped body
	// is spelled out.
	htmlDroppedPattern = regexp.MustCompile(`(?is)<script\b.*?(</script\s*>|$)|<style\b.*?(</style\s*>|$)`)
	htmlTagPattern     = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:[^<>"']|"[^"]*"|'[^']*')*)>`)
	htmlHrefPattern    = regexp.MustCompile(`(?i)\shref\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	htmlAltPattern     = regexp.MustCompile(`(?i)\salt\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// isMarkdown reports whether the Explorer previews the file as a document.
func isMarkdown(filePath string) bool {
	return slices.Contains(markdownExtensions, strings.ToLower(path.Ext(filePath)))
}

// markdownPreview renders a Markdown document as HTML that is safe to insert
// in the page: a repo's documents are not trusted, so nothing in one can run
// a script, load a resource or style the page. filePath is the document's
// path in its repo, which relative links start from.
func markdownPreview(lines []string, filePath string) (string, error) {
	frontMatter, body := splitFrontMatter(lines)

	var preview bytes.Buffer
	if len(frontMatter) > 0 {
		preview.WriteString(codeBlockHTML(frontMatter, "yaml"))
	}

	markdown := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(
			util.Prioritized(&previewRenderer{folder: path.Dir(filePath)}, previewRendererPriority),
		)),
	)
	if err := markdown.Convert([]byte(strings.Join(body, "\n")), &preview); err != nil {
		return "", err
	}

	return preview.String(), nil
}

// splitFrontMatter separates the YAML front matter from the document, which
// Markdown would otherwise read as a rule and a heading.
func splitFrontMatter(lines []string) (frontMatter, body []string) {
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t\r") != frontMatterFence {
		return nil, lines
	}

	length := slices.IndexFunc(lines[1:], func(line string) bool {
		return strings.TrimRight(line, " \t\r") == frontMatterFence
	})
	if length < 0 {
		return nil, lines
	}

	return lines[1 : length+1], lines[length+2:]
}

// codeBlockHTML highlights code the way the page's other excerpts are.
func codeBlockHTML(code []string, language string) string {
	return `<pre class="md-code"><code>` + strings.Join(langs.Highlight(code, language), "\n") + "</code></pre>\n"
}

// linkOpenTag opens the <a> of a link to target. A web or mail link leaves
// the page in a new tab. A link to a heading or to a file of the repo carries
// data attributes that app.js follows inside the Explorer. Any other target
// (another scheme, a path outside the repo) gets no destination at all, only
// a tooltip. folder is the document's folder in its repo.
func linkOpenTag(target, folder string) string {
	escapedTarget := html.EscapeString(target)
	unfollowed := `<a class="md-dead" title="` + escapedTarget + `">`

	parsed, err := url.Parse(target)
	if err != nil {
		return unfollowed
	}

	if slices.Contains(externalSchemes, strings.ToLower(parsed.Scheme)) {
		return `<a href="` + escapedTarget + `" title="` + escapedTarget + `" target="_blank" rel="noopener noreferrer">`
	}

	if parsed.Scheme != "" || parsed.Host != "" {
		return unfollowed
	}

	anchor := ` data-anchor-to="` + html.EscapeString(parsed.Fragment) + `"`
	if parsed.Path == "" {
		return `<a href="#"` + anchor + `>`
	}

	// A leading slash means the root of the repo, as on code hosts.
	filePath := strings.TrimPrefix(path.Clean(parsed.Path), "/")
	if !strings.HasPrefix(parsed.Path, "/") {
		filePath = path.Join(folder, parsed.Path)
	}

	isOutsideRepo := filePath == ".." || strings.HasPrefix(filePath, "../")
	if isOutsideRepo {
		return unfollowed
	}

	return `<a href="#" title="` + escapedTarget + `" data-file="` + html.EscapeString(filePath) + `"` + anchor + `>`
}

// imageHTML stands in for an image, which the page never fetches.
func imageHTML(alt, source string) string {
	if alt == "" {
		alt = path.Base(source)
	}

	return `<span class="md-img" title="` + html.EscapeString(source) + `">` + html.EscapeString(alt) + `</span>`
}

// sanitizeHTML keeps the formatting a document writes as raw HTML and drops
// the rest: the text of an unknown tag stays, a script's or style's does not.
// folder is the document's folder in its repo.
func sanitizeHTML(raw, folder string) string {
	raw = htmlCommentPattern.ReplaceAllString(raw, "")
	raw = htmlDroppedPattern.ReplaceAllString(raw, "")

	var safe strings.Builder
	writeText := func(text string) {
		safe.WriteString(html.EscapeString(html.UnescapeString(text)))
	}

	end := 0
	for _, span := range htmlTagPattern.FindAllStringSubmatchIndex(raw, -1) {
		writeText(raw[end:span[0]])
		end = span[1]

		slash, name, attributes := raw[span[2]:span[3]], strings.ToLower(raw[span[4]:span[5]]), raw[span[6]:span[7]]
		safe.WriteString(sanitizedTag(slash, name, attributes, folder))
	}

	writeText(raw[end:])

	return safe.String()
}

// sanitizedTag rewrites one raw HTML tag, or drops it. slash is "/" for a
// closing tag.
func sanitizedTag(slash, name, attributes, folder string) string {
	switch {
	case slices.Contains(formattingTags, name):
		return "<" + slash + name + ">"
	case name == "a" && slash != "":
		return "</a>"
	case name == "a":
		return linkOpenTag(attributeValue(htmlHrefPattern, attributes), folder)
	case name == "img":
		return imageHTML(attributeValue(htmlAltPattern, attributes), "image")
	default:
		return ""
	}
}

// attributeValue reads the attribute that pattern captures, quoted either
// way; it is empty when absent.
func attributeValue(pattern *regexp.Regexp, attributes string) string {
	match := pattern.FindStringSubmatch(attributes)
	if match == nil {
		return ""
	}

	return html.UnescapeString(match[1] + match[2])
}

// previewRenderer replaces goldmark's HTML for the nodes whose default
// output would point outside the page or miss what app.js needs.
type previewRenderer struct {
	folder string
}

// RegisterFuncs registers the overridden nodes with goldmark.
func (r *previewRenderer) RegisterFuncs(registry renderer.NodeRendererFuncRegisterer) {
	registry.Register(ast.KindHeading, r.heading)
	registry.Register(ast.KindFencedCodeBlock, r.fencedCode)
	registry.Register(ast.KindLink, r.link)
	registry.Register(ast.KindAutoLink, r.autoLink)
	registry.Register(ast.KindImage, r.image)
	registry.Register(ast.KindHTMLBlock, r.htmlBlock)
	registry.Register(ast.KindRawHTML, r.rawHTML)
}

// heading writes the anchor as data, since an id from a document could take
// the place of one of the page's own.
func (r *previewRenderer) heading(writer util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	heading := node.(*ast.Heading)
	tag := "h" + string(rune('0'+heading.Level))

	if !entering {
		_, _ = writer.WriteString("</" + tag + ">\n")

		return ast.WalkContinue, nil
	}

	anchor := ""
	if id, ok := heading.AttributeString("id"); ok {
		if slug, isBytes := id.([]byte); isBytes {
			anchor = string(slug)
		}
	}

	_, _ = writer.WriteString("<" + tag + ` data-anchor="` + html.EscapeString(anchor) + `">`)

	return ast.WalkContinue, nil
}

func (r *previewRenderer) fencedCode(writer util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}

	fence := node.(*ast.FencedCodeBlock)
	language := strings.ToLower(string(fence.Language(source)))
	code := strings.TrimSuffix(blockText(fence, source), "\n")

	if slices.Contains(diagramLanguages, language) {
		_, _ = writer.WriteString(diagramOpenTag + html.EscapeString(code) + "</pre>\n")

		return ast.WalkSkipChildren, nil
	}

	_, _ = writer.WriteString(codeBlockHTML(strings.Split(code, "\n"), language))

	return ast.WalkSkipChildren, nil
}

func (r *previewRenderer) link(writer util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		_, _ = writer.WriteString("</a>")

		return ast.WalkContinue, nil
	}

	_, _ = writer.WriteString(linkOpenTag(destination(node.(*ast.Link).Destination), r.folder))

	return ast.WalkContinue, nil
}

func (r *previewRenderer) autoLink(writer util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}

	link := node.(*ast.AutoLink)
	target := string(link.URL(source))
	if link.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(target), "mailto:") {
		target = "mailto:" + target
	}

	_, _ = writer.WriteString(linkOpenTag(target, r.folder) + html.EscapeString(string(link.Label(source))) + "</a>")

	return ast.WalkContinue, nil
}

func (r *previewRenderer) image(writer util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}

	image := node.(*ast.Image)
	_, _ = writer.WriteString(imageHTML(string(image.Text(source)), destination(image.Destination)))

	return ast.WalkSkipChildren, nil
}

func (r *previewRenderer) htmlBlock(writer util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}

	block := node.(*ast.HTMLBlock)
	raw := blockText(block, source)
	if block.HasClosure() {
		raw += string(block.ClosureLine.Value(source))
	}

	_, _ = writer.WriteString(sanitizeHTML(raw, r.folder))

	return ast.WalkContinue, nil
}

func (r *previewRenderer) rawHTML(writer util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}

	var raw strings.Builder

	segments := node.(*ast.RawHTML).Segments
	for i := range segments.Len() {
		segment := segments.At(i)
		raw.Write(segment.Value(source))
	}

	_, _ = writer.WriteString(sanitizeHTML(raw.String(), r.folder))

	return ast.WalkSkipChildren, nil
}

// blockText joins the source lines of a block node.
func blockText(node ast.Node, source []byte) string {
	var text strings.Builder

	lines := node.Lines()
	for i := range lines.Len() {
		line := lines.At(i)
		text.Write(line.Value(source))
	}

	return text.String()
}

// destination decodes the character references a link target may hold, so its
// scheme is judged on what a browser would read.
func destination(raw []byte) string {
	return string(util.ResolveEntityNames(util.ResolveNumericReferences(raw)))
}
