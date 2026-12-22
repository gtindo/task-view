package render

import (
	"errors"

	"github.com/gtindo/task-view/internal/engine"
	"github.com/gtindo/task-view/internal/langs"
)

// Row caps for one Explorer file: a static page carries every file it
// embeds, so it keeps them shorter than a server that sends one on demand.
const (
	// StaticExplorerRows caps a file embedded in a page written by open.
	StaticExplorerRows = 5000
	// ServedExplorerRows caps a file a server sends when it is opened.
	ServedExplorerRows = 20000
)

// ErrNoFile is returned for an Explorer file the run cannot show: an
// unknown or unresolved repo, or a path absent from its final state and
// from the diff.
var ErrNoFile = errors.New("no such file in the review's final state")

// ExplorerFile is one whole file as the Explorer shows it: every line of the
// final state, with the diff's removed lines interleaved where they were,
// so the page can fold them away and unfold one hunk on demand.
type ExplorerFile struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	// Status is the file's diff status, empty for a file the change leaves
	// as it is.
	Status    string `json:"status,omitempty"`
	OldPath   string `json:"oldPath,omitempty"`
	Language  string `json:"language,omitempty"`
	State     string `json:"state"`
	Rows      []Row  `json:"rows"`
	Truncated bool   `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
	// Preview is a Markdown file rendered as a document, empty for any other
	// file. The page inserts it as HTML, so it is always sanitized.
	Preview string `json:"preview,omitempty"`
	// ChangedSinceRun is set by a server for a worktree file modified after
	// the run that drew the page, whose rows may no longer match its hunks.
	ChangedSinceRun bool `json:"changedSinceRun,omitempty"`
}

// explorerKey identifies an Explorer file in the static page's data. NUL
// cannot occur in a repo id or a path, so the key is unambiguous.
func explorerKey(repoID, path string) string {
	return repoID + "\x00" + path
}

// explorerFile builds the Explorer's view of path in repoID's final state,
// capped at limit rows.
func (b *builder) explorerFile(repoID, path string, limit int) (*ExplorerFile, error) {
	repoState := b.run.Repo(repoID)
	if repoState == nil || !repoState.OK {
		return nil, ErrNoFile
	}

	language := repoState.Language(path, "")
	if language == "" {
		language = langs.ForFile(path)
	}

	file := &ExplorerFile{
		Repo:     repoID,
		Path:     path,
		Language: language,
		State:    repoState.Final,
	}

	diff := repoState.Diff(path)
	if repoState.Repo.IsContext() {
		diff = nil
	}

	if diff != nil {
		file.Status = diff.Status
		file.OldPath = renamedFrom(diff)
	}

	if diff != nil && diff.Status == engine.DiffDeleted {
		file.State = repoState.Initial
		if diff.Binary {
			file.Note = "binary file"

			return file, nil
		}

		oldLines, _ := b.highlighted(repoState, engine.StateInitial, diff.OldPath, language)
		file.Rows, file.Truncated = removedFileRows(oldLines, limit)

		return file, nil
	}

	lines, content := b.highlighted(repoState, engine.StateFinal, path, language)
	if !content.Exists {
		return nil, ErrNoFile
	}

	if content.Binary {
		file.Note = "binary file"

		return file, nil
	}

	var oldLines []string
	if diff != nil && diff.OldPath != "" {
		oldLines, _ = b.highlighted(repoState, engine.StateInitial, diff.OldPath, language)
	}

	file.Rows, file.Truncated = wholeFileRows(lines, oldLines, indexDiff(diff), limit)

	// A truncated file has no preview: a document cut anywhere would read as
	// if it ended there.
	hasPreview := isMarkdown(path) && !file.Truncated
	if !hasPreview {
		return file, nil
	}

	preview, err := markdownPreview(content.Lines, path)
	if err != nil {
		return nil, err
	}

	file.Preview = preview

	return file, nil
}

// wholeFileRows renders every final line with the removed lines interleaved,
// stopping at limit rows. An unchanged file has an empty index, so its rows
// are all context.
func wholeFileRows(lines, oldLines []string, index *diffIndex, limit int) (rows []Row, truncated bool) {
	rows = diffRows(lines, oldLines, index, 1, len(lines), noFocus)
	if len(rows) > limit {
		return rows[:limit], true
	}

	return rows, false
}

// removedFileRows renders a deleted file: all its lines, removed.
func removedFileRows(oldLines []string, limit int) (rows []Row, truncated bool) {
	for i, lineHTML := range oldLines {
		if i == limit {
			return rows, true
		}

		rows = append(rows, Row{Type: rowRemoved, Old: i + 1, HTML: lineHTML})
	}

	return rows, false
}

// staticExplorerFiles embeds, for a page written by open, the files the
// Explorer can show without a server: every changed file and every file a
// ref points at, in their final state.
func (b *builder) staticExplorerFiles() map[string]*ExplorerFile {
	files := map[string]*ExplorerFile{}
	add := func(repoID, path string) {
		key := explorerKey(repoID, path)
		if _, seen := files[key]; seen {
			return
		}

		if file, err := b.explorerFile(repoID, path, StaticExplorerRows); err == nil {
			files[key] = file
		}
	}

	for _, repoState := range b.run.Repos {
		if repoState.Repo.IsContext() {
			continue
		}

		for _, fileDiff := range repoState.Files {
			add(repoState.Repo.ID, fileDiff.Key())
		}
	}

	for _, refLoc := range b.run.Review.AllRefs() {
		readsFinalState := refLoc.Ref.File != "" && refLoc.Ref.At == ""
		if readsFinalState {
			add(refLoc.Ref.Repo, refLoc.Ref.File)
		}
	}

	return files
}

// changedPaths lists a repo's changed files with their diff status, for the
// Explorer's tree: the files it marks, deleted ones included, which a
// listing of the final state leaves out.
func changedPaths(repoState *engine.RepoState) map[string]string {
	statuses := map[string]string{}
	if repoState.Repo.IsContext() {
		return statuses
	}

	for _, fileDiff := range repoState.Files {
		statuses[fileDiff.Key()] = fileDiff.Status
	}

	return statuses
}

// ExplorerTree is one repo's file list for a served Explorer: every path of
// the final state, plus the changed files with their status.
type ExplorerTree struct {
	Repo    string            `json:"repo"`
	Paths   []string          `json:"paths"`
	Changed map[string]string `json:"changed"`
}
