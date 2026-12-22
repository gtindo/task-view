package serve

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gtindo/task-view/internal/engine"
	"github.com/gtindo/task-view/internal/fixture"
	"github.com/gtindo/task-view/internal/render"
	"github.com/gtindo/task-view/internal/review"
)

// served is a server over the fixture's .review/ folder holding two
// accurate reviews, older first, and the test client that talks to it.
type served struct {
	set    *fixture.Set
	dir    string
	server *Server
	http   *httptest.Server
}

func writeReview(t *testing.T, path string, rev *review.Review, modified time.Time) {
	t.Helper()

	data, err := json.Marshal(rev)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func newServed(t *testing.T) *served {
	t.Helper()

	set := fixture.Build(t)
	dir := filepath.Join(set.Web, ".review")
	if err := os.MkdirAll(filepath.Join(dir, "generated"), 0o755); err != nil {
		t.Fatal(err)
	}

	older := time.Now().Add(-time.Hour)
	first := set.Review()
	first.Summary = "Milestone one.\nSecond line."
	writeReview(t, filepath.Join(dir, "change-m1.json"), first, older)
	second := set.Review()
	second.Summary = "Milestone two."
	writeReview(t, filepath.Join(dir, "change-m2.json"), second, time.Now())

	server, err := New(Options{
		Path:    dir,
		Version: "test",
		Report: func(string, *engine.Engine) string {
			return "REPORT"
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	return &served{set: set, dir: dir, server: server, http: httpServer}
}

// get fetches path without following redirects.
func (s *served) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	response, err := client.Get(s.http.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}

	return response, string(body)
}

var pageDataPattern = regexp.MustCompile(`(?s)<script type="application/json" id="review-data">(.*?)</script>`)

// pageServed decodes the served block of a page's data.
func pageServed(t *testing.T, page string) render.Served {
	t.Helper()

	match := pageDataPattern.FindStringSubmatch(page)
	if match == nil {
		t.Fatalf("no page data in %.200s", page)
	}

	var data struct {
		Served render.Served `json:"served"`
	}
	if err := json.Unmarshal([]byte(match[1]), &data); err != nil {
		t.Fatal(err)
	}

	return data.Served
}

func TestIndexRedirectsToNewest(t *testing.T) {
	srv := newServed(t)

	response, _ := srv.get(t, "/")
	if response.StatusCode != http.StatusFound || response.Header.Get("Location") != "/r/change-m2/" {
		t.Fatalf("got %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
}

func TestPageListsReviewsAndEmbedsNoExplorerFiles(t *testing.T) {
	srv := newServed(t)

	response, page := srv.get(t, "/r/change-m1/")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", response.StatusCode, page)
	}

	info := pageServed(t, page)
	names := []string{}
	for _, item := range info.Reviews {
		names = append(names, item.Name)
	}

	if !slices.Equal(names, []string{"change-m2", "change-m1"}) || info.Current != "change-m1" || info.RunID == "" {
		t.Fatalf("served block: %+v", info)
	}

	if info.Reviews[1].Summary != "Milestone one." || info.Reviews[1].ExitCode == nil || *info.Reviews[1].ExitCode != 0 {
		t.Errorf("checked review entry: %+v", info.Reviews[1])
	}

	if info.Reviews[0].ExitCode != nil {
		t.Errorf("unchecked review has an exit code: %+v", info.Reviews[0])
	}

	if !strings.Contains(page, `<script type="application/json" id="explorer-data">null`) {
		t.Error("a served page embeds Explorer files")
	}

	// Laziness: drawing the page lists no tree.
	repoState := srv.server.runs["change-m1"].run.Repo("web")
	if repoState.Listed() {
		t.Error("the page request listed the repo's files")
	}
}

func TestReloadChecksAgain(t *testing.T) {
	srv := newServed(t)

	_, before := srv.get(t, "/r/change-m1/")
	rev := srv.set.Review()
	rev.Summary = "Rewritten by the agent."
	writeReview(t, filepath.Join(srv.dir, "change-m1.json"), rev, time.Now().Add(-time.Hour))

	_, after := srv.get(t, "/r/change-m1/")
	if !strings.Contains(after, "Rewritten by the agent.") {
		t.Error("reload did not show the rewritten review")
	}

	if pageServed(t, before).RunID == pageServed(t, after).RunID {
		t.Error("the reload reused the earlier run")
	}
}

func TestExplorerRequests(t *testing.T) {
	srv := newServed(t)

	_, page := srv.get(t, "/r/change-m1/")
	runURL := "/r/change-m1/" + pageServed(t, page).RunID

	response, body := srv.get(t, runURL+"/tree?repo=web")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tree: %d %s", response.StatusCode, body)
	}

	var tree render.ExplorerTree
	if err := json.Unmarshal([]byte(body), &tree); err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(tree.Paths, "src/untracked.ts") || tree.Changed["src/old.ts"] != engine.DiffDeleted {
		t.Errorf("tree: %+v", tree)
	}

	response, body = srv.get(t, runURL+"/file?repo=web&path="+url.QueryEscape("src/a.ts"))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("file: %d %s", response.StatusCode, body)
	}

	var file render.ExplorerFile
	if err := json.Unmarshal([]byte(body), &file); err != nil {
		t.Fatal(err)
	}

	hasAdded := slices.ContainsFunc(file.Rows, func(row render.Row) bool { return row.Type == "add" })
	hasRemoved := slices.ContainsFunc(file.Rows, func(row render.Row) bool { return row.Type == "del" })
	if file.Status != engine.DiffModified || !hasAdded || !hasRemoved {
		t.Errorf("file: status %q, added %v, removed %v", file.Status, hasAdded, hasRemoved)
	}

	refused := []string{
		"/file?repo=web&path=" + url.QueryEscape("../mock/handlers.ts"),
		"/file?repo=web&path=" + url.QueryEscape("/etc/passwd"),
		"/file?repo=web&path=nothing.ts",
		"/file?repo=nope&path=src/a.ts",
		"/tree?repo=nope",
	}
	for _, request := range refused {
		if response, _ := srv.get(t, runURL+request); response.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", request, response.StatusCode)
		}
	}

	srv.get(t, "/r/change-m1/")
	if response, _ := srv.get(t, runURL+"/tree?repo=web"); response.StatusCode != http.StatusGone {
		t.Errorf("stale run: status %d, want 410", response.StatusCode)
	}
}

func TestServesMermaidForDiagrams(t *testing.T) {
	srv := newServed(t)

	_, page := srv.get(t, "/r/change-m1/")
	if !strings.Contains(page, `id="mermaid-data"></script>`) {
		t.Error("a served page embeds the diagram library")
	}

	// The client decompresses it, as a browser does.
	response, body := srv.get(t, pageServed(t, page).MermaidURL)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `globalThis["mermaid"]`) {
		t.Errorf("library: status %d, %d bytes", response.StatusCode, len(body))
	}

	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/javascript") {
		t.Errorf("content type %q", contentType)
	}
}

func TestBrokenReviewGetsReport(t *testing.T) {
	srv := newServed(t)
	if err := os.WriteFile(filepath.Join(srv.dir, "change-bad.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	response, page := srv.get(t, "/r/change-bad/")
	if response.StatusCode != http.StatusOK || !strings.Contains(page, "REPORT") || strings.Contains(page, "review-data") {
		t.Fatalf("status %d: %.300s", response.StatusCode, page)
	}

	if response, _ := srv.get(t, "/r/change-none/"); response.StatusCode != http.StatusNotFound {
		t.Errorf("unknown review: status %d", response.StatusCode)
	}
}

func TestRejectsForeignHost(t *testing.T) {
	srv := newServed(t)

	request, err := http.NewRequest(http.MethodGet, srv.http.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}

	request.Host = "evil.example:7420"
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusForbidden {
		t.Errorf("status %d, want 403", response.StatusCode)
	}

	for _, host := range []string{"localhost:7420", "127.0.0.1", "[::1]:80"} {
		if !isLoopbackHost(host) {
			t.Errorf("%s refused", host)
		}
	}
}

func TestNewNeedsReviews(t *testing.T) {
	empty := t.TempDir()
	if _, err := New(Options{Path: empty}); err == nil {
		t.Error("an empty folder was accepted")
	}

	if _, err := New(Options{Path: filepath.Join(empty, "missing.json")}); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestNewestFirst(t *testing.T) {
	now := time.Now()
	got := newestFirst([]entry{
		{name: "b", modified: now},
		{name: "old", modified: now.Add(-time.Minute)},
		{name: "a", modified: now},
	})

	names := []string{got[0].name, got[1].name, got[2].name}
	if !slices.Equal(names, []string{"a", "b", "old"}) {
		t.Errorf("got %q", names)
	}
}

func TestCandidatePorts(t *testing.T) {
	if got := candidatePorts(8000, true); !slices.Equal(got, []int{8000}) {
		t.Errorf("explicit: %v", got)
	}

	got := candidatePorts(defaultPortFlagForTest, false)
	if len(got) != portTries+1 || got[0] != DefaultPort || got[portTries-1] != DefaultPort+portTries-1 || got[portTries] != 0 {
		t.Errorf("default: %v", got)
	}
}

// defaultPortFlagForTest stands for "no --port": candidatePorts ignores the
// value when the port was not given.
const defaultPortFlagForTest = -1
