// Package serve shows review views from a local server instead of a file, so
// several review files (one per milestone of a long run, say) can be read
// from one place and the Explorer can browse whole repos. Every page load
// checks its review again; the Explorer's tree and files are only read when
// the page asks for them.
package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gtindo/task-view/internal/engine"
	"github.com/gtindo/task-view/internal/render"
	"github.com/gtindo/task-view/internal/review"
)

// DefaultPort is the first port tried. It is fixed rather than picked by
// the system because the browser keeps review progress per origin: the same
// port keeps the read marks from one run of serve to the next.
const DefaultPort = 7420

// portTries is how many ports from DefaultPort are tried before the system
// picks one.
const portTries = 20

// reviewExt is the extension of the files a folder is served from.
const reviewExt = ".json"

// summaryLimit caps the summary line the review picker shows.
const summaryLimit = 120

// readHeaderTimeout bounds how long a client may take to send its headers.
const readHeaderTimeout = 10 * time.Second

// shutdownTimeout bounds how long open requests may finish after Ctrl-C.
const shutdownTimeout = 5 * time.Second

// ErrNoReviews is returned for a folder without any review file.
var ErrNoReviews = errors.New("no *.json review file")

// Options configures a server.
type Options struct {
	// Path is a review file, or a folder whose *.json files are reviews.
	Path string
	// Version is the task-view version recorded in the pages.
	Version string
	// ScanSiblings turns on the unlisted-repo check, as in open.
	ScanSiblings bool
	// Report formats the text report of a run, as validate prints it, for
	// reviews the server cannot draw views for.
	Report func(reviewPath string, run *engine.Engine) string
}

// Server serves the reviews of one file or folder.
type Server struct {
	options Options
	folder  bool
	// instance tells this server's runs apart from those of an earlier
	// server on the same port, whose pages may still be open.
	instance string

	mutex   sync.Mutex
	nextRun int
	runs    map[string]*reviewRun // latest run by review name
}

// reviewRun is one check of a review and the page it drew. The engine's
// repo states cache what they read in plain maps, so every use of a run
// holds its mutex.
type reviewRun struct {
	id      string
	order   int
	started time.Time
	run     *engine.Engine
	page    *render.Page
	mutex   sync.Mutex
}

// entry is one review file the server holds.
type entry struct {
	name     string
	path     string
	modified time.Time
}

// New prepares a server for options.Path, failing when it does not exist
// or is a folder without review files.
func New(options Options) (*Server, error) {
	info, err := os.Stat(options.Path)
	if err != nil {
		return nil, err
	}

	server := &Server{
		options:  options,
		folder:   info.IsDir(),
		instance: strconv.FormatInt(time.Now().UnixNano(), 36),
		runs:     map[string]*reviewRun{},
	}

	entries, err := server.entries()
	if err != nil {
		return nil, err
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("%s: %w", options.Path, ErrNoReviews)
	}

	return server, nil
}

// entries lists the review files, newest first. A folder is read again on
// every call, so files added while the server runs show up.
func (s *Server) entries() ([]entry, error) {
	if !s.folder {
		info, err := os.Stat(s.options.Path)
		if err != nil {
			return nil, err
		}

		return []entry{newEntry(s.options.Path, info)}, nil
	}

	dirEntries, err := os.ReadDir(s.options.Path)
	if err != nil {
		return nil, err
	}

	var entries []entry
	for _, dirEntry := range dirEntries {
		isReviewFile := !dirEntry.IsDir() && strings.HasSuffix(dirEntry.Name(), reviewExt)
		if !isReviewFile {
			continue
		}

		info, err := dirEntry.Info()
		if err != nil {
			continue
		}

		entries = append(entries, newEntry(filepath.Join(s.options.Path, dirEntry.Name()), info))
	}

	return newestFirst(entries), nil
}

func newEntry(path string, info os.FileInfo) entry {
	return entry{
		name:     strings.TrimSuffix(filepath.Base(path), reviewExt),
		path:     path,
		modified: info.ModTime(),
	}
}

// newestFirst orders entries by modification time, newest first, then by
// name so equal times keep a stable order.
func newestFirst(entries []entry) []entry {
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(left, right entry) int {
		if byTime := right.modified.Compare(left.modified); byTime != 0 {
			return byTime
		}

		return strings.Compare(left.name, right.name)
	})

	return sorted
}

// reviewURL is where a review's page is served.
func reviewURL(name string) string {
	return "/r/" + url.PathEscape(name) + "/"
}

// Handler routes the server's pages and Explorer requests, refusing any
// request whose Host is not a loopback name.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /r/{name}/{$}", s.handlePage)
	mux.HandleFunc("GET /r/{name}/{run}/tree", s.handleTree)
	mux.HandleFunc("GET /r/{name}/{run}/file", s.handleFile)
	mux.HandleFunc("GET "+render.MermaidPath, handleMermaid)

	return loopbackOnly(mux)
}

// loopbackOnly rejects requests addressed to anything but a loopback name,
// so a web page cannot reach the server by pointing its own domain at
// 127.0.0.1 (DNS rebinding).
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !isLoopbackHost(request.Host) {
			http.Error(writer, "task-view serves loopback addresses only", http.StatusForbidden)

			return
		}

		next.ServeHTTP(writer, request)
	})
}

// isLoopbackHost reports whether a Host header names this machine.
func isLoopbackHost(host string) bool {
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}

	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}

	address := net.ParseIP(host)

	return address != nil && address.IsLoopback()
}

func (s *Server) handleIndex(writer http.ResponseWriter, request *http.Request) {
	entries, err := s.entries()
	if err != nil || len(entries) == 0 {
		http.Error(writer, "no review file in "+s.options.Path, http.StatusNotFound)

		return
	}

	http.Redirect(writer, request, reviewURL(entries[0].name), http.StatusFound)
}

func (s *Server) handlePage(writer http.ResponseWriter, request *http.Request) {
	entries, err := s.entries()
	if err != nil {
		http.Error(writer, err.Error(), http.StatusInternalServerError)

		return
	}

	name := request.PathValue("name")
	index := slices.IndexFunc(entries, func(candidate entry) bool { return candidate.name == name })
	if index < 0 {
		http.Error(writer, "no review named "+name, http.StatusNotFound)

		return
	}

	current := s.check(entries[index])
	served := &render.Served{
		RunID:      current.id,
		Current:    name,
		MermaidURL: render.MermaidPath,
		Reviews:    s.picker(entries),
	}

	writer.Header().Set("Cache-Control", "no-store")

	// Like open, a review that fails the schema or the environment checks
	// gets no views, which would mislead; its report says what to fix.
	if current.run.ExitCode >= review.ExitSchema {
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = writer.Write(render.Report(name, s.options.Report(entries[index].path, current.run), served))

		return
	}

	current.mutex.Lock()
	page, err := current.page.HTML(served)
	current.mutex.Unlock()

	if err != nil {
		http.Error(writer, "cannot render page: "+err.Error(), http.StatusInternalServerError)

		return
	}

	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = writer.Write(page)
}

// check runs a review's checks and keeps the run as the review's latest,
// unless a run started later already finished.
func (s *Server) check(reviewEntry entry) *reviewRun {
	s.mutex.Lock()
	s.nextRun++
	order := s.nextRun
	s.mutex.Unlock()

	started := time.Now()
	run := engine.Run(reviewEntry.path, engine.Options{ScanSiblings: s.options.ScanSiblings})
	current := &reviewRun{
		id:      fmt.Sprintf("%s-%d", s.instance, order),
		order:   order,
		started: started,
		run:     run,
		page:    render.NewPage(run, s.options.Version),
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()

	if latest, ok := s.runs[reviewEntry.name]; !ok || latest.order < order {
		s.runs[reviewEntry.name] = current
	}

	return current
}

// picker lists the reviews for the page's review picker, with each one's
// summary line and the exit code of its last check on this server.
func (s *Server) picker(entries []entry) []render.ServedReview {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	reviews := make([]render.ServedReview, 0, len(entries))
	for _, reviewEntry := range entries {
		item := render.ServedReview{
			Name:     reviewEntry.name,
			URL:      reviewURL(reviewEntry.name),
			Summary:  summaryLine(reviewEntry.path),
			Modified: reviewEntry.modified.Format(time.RFC3339),
		}

		if latest, ok := s.runs[reviewEntry.name]; ok {
			exitCode := latest.run.ExitCode
			item.ExitCode = &exitCode
		}

		reviews = append(reviews, item)
	}

	return reviews
}

// summaryLine reads only a review file's summary, without checking it, and
// keeps its first line: the picker needs a hint of each review, not a run.
func summaryLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	var head struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return ""
	}

	line, _, _ := strings.Cut(strings.TrimSpace(head.Summary), "\n")
	if runes := []rune(line); len(runes) > summaryLimit {
		line = string(runes[:summaryLimit-1]) + "…"
	}

	return line
}

// runFor finds the run an Explorer request names. A request for an older
// run gets 410: its page shows a run the server no longer keeps, and a file
// read for a newer run could disagree with that page's hunks.
func (s *Server) runFor(writer http.ResponseWriter, request *http.Request) *reviewRun {
	s.mutex.Lock()
	latest, ok := s.runs[request.PathValue("name")]
	s.mutex.Unlock()

	if !ok || latest.id != request.PathValue("run") {
		http.Error(writer, "the review was checked again since this page loaded: reload it", http.StatusGone)

		return nil
	}

	return latest
}

func (s *Server) handleTree(writer http.ResponseWriter, request *http.Request) {
	current := s.runFor(writer, request)
	if current == nil {
		return
	}

	current.mutex.Lock()
	tree, err := current.page.Tree(request.URL.Query().Get("repo"))
	current.mutex.Unlock()

	if err != nil {
		http.Error(writer, err.Error(), http.StatusNotFound)

		return
	}

	writeJSON(writer, tree)
}

func (s *Server) handleFile(writer http.ResponseWriter, request *http.Request) {
	current := s.runFor(writer, request)
	if current == nil {
		return
	}

	query := request.URL.Query()
	repoID, path := query.Get("repo"), query.Get("path")

	current.mutex.Lock()
	file, err := current.file(repoID, path)
	current.mutex.Unlock()

	if err != nil {
		http.Error(writer, err.Error(), http.StatusNotFound)

		return
	}

	writeJSON(writer, file)
}

// handleMermaid sends the diagram library, compressed as it is embedded:
// only the pages of this server ask for it, and every browser takes gzip.
func handleMermaid(writer http.ResponseWriter, _ *http.Request) {
	writer.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	writer.Header().Set("Content-Encoding", "gzip")
	writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = writer.Write(render.MermaidGzip())
}

// file builds an Explorer file, but only for a path of the repo's final
// state or of its diff, so a request can never read outside the repo.
func (r *reviewRun) file(repoID, path string) (*render.ExplorerFile, error) {
	if !review.CleanPath(path) || path == "" {
		return nil, render.ErrNoFile
	}

	tree, err := r.page.Tree(repoID)
	if err != nil {
		return nil, err
	}

	_, changed := tree.Changed[path]
	_, listed := slices.BinarySearch(tree.Paths, path)
	if !changed && !listed {
		return nil, render.ErrNoFile
	}

	file, err := r.page.File(repoID, path)
	if err != nil {
		return nil, err
	}

	repoState := r.run.Repo(repoID)
	if repoState.Final == review.Worktree {
		info, err := os.Stat(filepath.Join(repoState.Abs, filepath.FromSlash(path)))
		file.ChangedSinceRun = err == nil && info.ModTime().After(r.started)
	}

	return file, nil
}

func writeJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	// The client is gone when the write fails; there is nobody to tell.
	_ = json.NewEncoder(writer).Encode(value)
}

// candidatePorts lists the ports to try in order: exactly the one asked for
// when it was given, else DefaultPort and the ports after it, then 0 for one
// the system picks.
func candidatePorts(port int, explicit bool) []int {
	if explicit {
		return []int{port}
	}

	ports := make([]int, 0, portTries+1)
	for offset := range portTries {
		ports = append(ports, DefaultPort+offset)
	}

	return append(ports, 0)
}

// Listen binds the loopback interface on the first free candidate port.
// port is used alone when explicit is true.
func Listen(port int, explicit bool) (net.Listener, error) {
	var lastErr error
	for _, candidate := range candidatePorts(port, explicit) {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(candidate)))
		if err == nil {
			return listener, nil
		}

		lastErr = err
	}

	return nil, lastErr
}

// Serve answers requests on listener until ctx is done, then lets open
// requests finish for a few seconds.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	httpServer := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	stopped := make(chan error, 1)
	go func() { stopped <- httpServer.Serve(listener) }()

	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	return httpServer.Shutdown(shutdownCtx)
}
