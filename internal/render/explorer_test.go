package render

import (
	"encoding/json"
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

func TestStaticPageEmbedsChangedAndReferencedFiles(t *testing.T) {
	set := fixture.Build(t)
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

	match := explorerDataPattern.FindSubmatch(page)
	if match == nil {
		t.Fatal("no Explorer block")
	}

	var files map[string]*ExplorerFile
	if err := json.Unmarshal(match[1], &files); err != nil {
		t.Fatal(err)
	}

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

	if strings.Contains(string(page), `"served"`) {
		t.Error("a static page carries a served block")
	}
}
