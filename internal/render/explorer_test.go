package render

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/gtindo/task-view/internal/engine"
	"github.com/gtindo/task-view/internal/fixture"
)

// rowShape writes rows as "type:old:new" for compact comparisons.
func rowShape(rows []Row) string {
	shapes := make([]string, 0, len(rows))
	for _, row := range rows {
		shapes = append(shapes, row.Type+":"+itoa(row.Old)+":"+itoa(row.New))
	}

	return strings.Join(shapes, " ")
}

func itoa(number int) string {
	if number == 0 {
		return "-"
	}

	return strconv.Itoa(number)
}

func TestWholeFileRows(t *testing.T) {
	// Line 2 replaced, line 4 removed after line 3, line 5 added at the end.
	diff := &engine.FileDiff{Path: "a", OldPath: "a", Status: engine.DiffModified, Hunks: []*engine.Hunk{
		{OldStart: 2, OldCount: 1, NewStart: 2, NewCount: 1},
		{OldStart: 4, OldCount: 1, NewStart: 3, NewCount: 0},
		{OldStart: 5, OldCount: 0, NewStart: 4, NewCount: 1},
	}}
	lines := []string{"one", "TWO", "three", "five"}
	oldLines := []string{"one", "two", "three", "four"}

	rows, truncated := wholeFileRows(lines, oldLines, indexDiff(diff), StaticExplorerRows)
	if want := "ctx:1:1 del:2:- add:-:2 ctx:3:3 del:4:- add:-:4"; rowShape(rows) != want || truncated {
		t.Errorf("got %s (truncated %v), want %s", rowShape(rows), truncated, want)
	}

	unchanged, _ := wholeFileRows(lines, nil, indexDiff(nil), StaticExplorerRows)
	if want := "ctx:1:1 ctx:2:2 ctx:3:3 ctx:4:4"; rowShape(unchanged) != want {
		t.Errorf("unchanged: got %s", rowShape(unchanged))
	}

	capped, truncated := wholeFileRows(lines, nil, indexDiff(nil), 2)
	if len(capped) != 2 || !truncated {
		t.Errorf("cap: %d rows, truncated %v", len(capped), truncated)
	}

	removed, truncated := removedFileRows([]string{"a", "b"}, StaticExplorerRows)
	if rowShape(removed) != "del:1:- del:2:-" || truncated {
		t.Errorf("deleted file: got %s", rowShape(removed))
	}
}

var explorerDataPattern = regexp.MustCompile(`(?s)<script type="application/json" id="explorer-data">(.*?)</script>`)

// staticPage renders the page open writes for the fixture's accurate review.
func staticPage(t *testing.T, set *fixture.Set) string {
	t.Helper()

	data, err := json.Marshal(set.Review())
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(set.Web, ".review", "change-fixture.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	page, err := HTML(engine.Run(path, engine.Options{}), "test")
	if err != nil {
		t.Fatal(err)
	}

	return string(page)
}

// embeddedFiles decodes the Explorer files a static page carries.
func embeddedFiles(t *testing.T, page string) map[string]*ExplorerFile {
	t.Helper()

	match := explorerDataPattern.FindStringSubmatch(page)
	if match == nil {
		t.Fatal("no Explorer block")
	}

	var files map[string]*ExplorerFile
	if err := json.Unmarshal([]byte(match[1]), &files); err != nil {
		t.Fatal(err)
	}

	return files
}

func TestStaticPageEmbedsChangedAndReferencedFiles(t *testing.T) {
	page := staticPage(t, fixture.Build(t))
	files := embeddedFiles(t, page)

	for _, key := range []string{"web\x00src/a.ts", "web\x00src/untracked.ts", "web\x00src/old.ts", "mock\x00handlers.ts"} {
		if files[key] == nil {
			t.Errorf("%q not embedded; have %d files", key, len(files))
		}
	}

	if deleted := files["web\x00src/old.ts"]; deleted != nil && deleted.Status != engine.DiffDeleted {
		t.Errorf("deleted file: %+v", deleted)
	}

	if binary := files["web\x00img.png"]; binary == nil || binary.Note != "binary file" {
		t.Errorf("binary file: %+v", binary)
	}

	if strings.Contains(page, `"served"`) {
		t.Error("a static page carries a served block")
	}
}

const emptyMermaidBlock = `<script type="text/plain" id="mermaid-data"></script>`

func TestStaticPageCarriesMermaidOnlyForDiagrams(t *testing.T) {
	set := fixture.Build(t)
	writeDoc := func(content string) {
		if err := os.WriteFile(filepath.Join(set.Web, "guide.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The placeholders are what a review of this package's own files holds.
	writeDoc("# Guide\n\n{{VENDOR}} {{MERMAID}} {{APP}}\n")

	page := staticPage(t, set)
	if !strings.Contains(page, emptyMermaidBlock) {
		t.Error("a page without a diagram carries the diagram library")
	}

	guide := embeddedFiles(t, page)["web\x00guide.md"]
	if guide == nil || !strings.Contains(guide.Preview, "{{VENDOR}} {{MERMAID}} {{APP}}") {
		t.Errorf("a placeholder in a document was replaced: %+v", guide)
	}

	if code := embeddedFiles(t, page)["web\x00src/a.ts"]; code == nil || code.Preview != "" {
		t.Errorf("a code file has a preview: %+v", code)
	}

	writeDoc("```mermaid\nflowchart LR\n  a --> b\n```\n")

	if strings.Contains(staticPage(t, set), emptyMermaidBlock) {
		t.Error("a page with a diagram lacks the diagram library")
	}
}

func TestMermaidGzip(t *testing.T) {
	reader, err := gzip.NewReader(bytes.NewReader(MermaidGzip()))
	if err != nil {
		t.Fatal(err)
	}

	source, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(source), `globalThis["mermaid"]`) {
		t.Error("the library does not set the mermaid global app.js reads")
	}
}
