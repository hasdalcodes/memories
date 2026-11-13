package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"memories/internal/metawrite"
	"memories/internal/trips"
)

// TrashDir is the hidden folder inside each library root that holds deleted
// files until the trash is emptied (the scanner skips hidden folders).
const TrashDir = ".memories-trash"

// MaxBatch caps how many items one file operation may touch.
const MaxBatch = 10000

var (
	ErrBadTarget = errors.New("invalid target")
	ErrBatch     = fmt.Errorf("select 1 to %d items", MaxBatch)
)

// fileMu serializes everything that changes files on disk (moves, trash,
// metadata writes, edited copies) within the process.
var fileMu sync.Mutex

// Files performs file operations for item owners.
type Files struct {
	DB      *sql.DB
	Trips   trips.Params
	Writer  *MetaWriter                                                     // kicked after metadata changes (may be nil)
	OnPurge func(ids []int64)                                               // called after media rows are deleted (thumbnail cleanup)
	Index   func(ctx context.Context, root Root, rel string) (int64, error) // indexes one new file (edited copies)
}

type fileItem struct {
	ID       int64
	RootID   int64
	RootPath string
	RootName string
	Rel      string
	Mime     string
	Kind     string
	Local    string
	TakenUTC int64
}

func (it fileItem) abs() string { return filepath.Join(it.RootPath, filepath.FromSlash(it.Rel)) }

func (it fileItem) label() string { return it.RootName + " / " + it.Rel }

const fileItemCols = `m.id, m.root_id, r.path, r.name, m.rel_path, COALESCE(m.mime,''), m.kind, COALESCE(m.taken_local,''), COALESCE(m.taken_at_utc,0)`

func scanFileItem(sc interface{ Scan(...any) error }) (fileItem, error) {
	var it fileItem
	err := sc.Scan(&it.ID, &it.RootID, &it.RootPath, &it.RootName, &it.Rel, &it.Mime, &it.Kind, &it.Local, &it.TakenUTC)
	return it, err
}

// loadItems returns owner's items among ids matching cond (oldest first).
func loadItems(ctx context.Context, q queryer, owner int64, ids []int64, cond string) ([]fileItem, error) {
	if len(ids) == 0 || len(ids) > MaxBatch {
		return nil, ErrBatch
	}
	var out []fileItem
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{owner}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := q.QueryContext(ctx, `SELECT `+fileItemCols+` FROM media m JOIN library_roots r ON r.id = m.root_id
			WHERE r.owner_id = ? AND `+cond+` AND m.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, err := scanFileItem(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TakenUTC != out[j].TakenUTC {
			return out[i].TakenUTC < out[j].TakenUTC
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

const liveItem = `m.missing = 0 AND m.trashed_at IS NULL`

// CanWrite explains why path (a file or folder) can't be changed, or "" if it can.
func CanWrite(p string) string {
	if err := unix.Access(p, unix.W_OK); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "not found on disk"
		}
		if errors.Is(err, unix.EROFS) {
			return "the disk is read-only"
		}
		return "no permission to change it"
	}
	return ""
}

// canCreateIn explains why a file can't be created in dir (which may not
// exist yet: its nearest existing parent must be writable).
func canCreateIn(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		st, err := os.Stat(d)
		if err == nil {
			if !st.IsDir() {
				return "a file is in the way of the folder"
			}
			if why := CanWrite(d); why != "" {
				return "target folder: " + why
			}
			return ""
		}
		if filepath.Dir(d) == d {
			return "target folder not found"
		}
	}
}

// canMove explains why the file at abs can't be moved or deleted.
func canMove(abs string) string {
	if _, err := os.Lstat(abs); err != nil {
		return "not found on disk"
	}
	if why := CanWrite(filepath.Dir(abs)); why != "" {
		return "folder: " + why
	}
	return ""
}

// cleanFolder validates a folder path inside a root ("" = the root itself).
func cleanFolder(s string) (string, error) {
	s = strings.Trim(strings.TrimSpace(s), "/")
	if s == "" {
		return "", nil
	}
	parts := strings.Split(s, "/")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, ".") || strings.ContainsRune(p, 0) {
			return "", fmt.Errorf("%w: folder names can't be empty or start with a dot", ErrBadTarget)
		}
		parts[i] = p
	}
	return strings.Join(parts, "/"), nil
}

// cleanName validates a file name chosen by the user; the extension must stay.
func cleanFileName(name, oldName string) (string, string) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", "the name is empty"
	case strings.ContainsAny(name, "/\x00"):
		return "", "names can't contain /"
	case strings.HasPrefix(name, "."):
		return "", "names can't start with a dot"
	case !strings.EqualFold(path.Ext(name), path.Ext(oldName)):
		return "", "keep the " + path.Ext(oldName) + " extension"
	case len(name) > 255:
		return "", "the name is too long"
	}
	return name, ""
}

// withSuffix returns "name (n).ext".
func withSuffix(name string, n int) string {
	ext := path.Ext(name)
	return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
}

// Planned is one row of a preview.
type Planned struct {
	ID      int64  `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Name    string `json:"name"`
	Renamed bool   `json:"renamed"`           // the name was taken: a number was added
	Problem string `json:"problem,omitempty"` // why this item will be skipped
	item    fileItem
	rootID  int64
	rel     string
}

// Plan is a preview of a file operation.
type Plan struct {
	Items []Planned `json:"items"`
	Ready int       `json:"ready"` // items that will change
}

// namer hands out free names in a folder, remembering those already
// planned in this batch.
type namer struct {
	ctx   context.Context
	q     queryer
	taken map[string]bool // root:rel
}

func (n *namer) free(rootID int64, rootPath, rel string, self int64) bool {
	key := fmt.Sprint(rootID, ":", rel)
	if n.taken[key] {
		return false
	}
	abs := filepath.Join(rootPath, filepath.FromSlash(rel))
	if _, err := os.Lstat(abs); err == nil {
		return false
	}
	if _, err := os.Lstat(metawrite.SidecarPath(abs)); err == nil {
		return false
	}
	var id int64
	err := n.q.QueryRowContext(n.ctx, `SELECT id FROM media WHERE root_id = ? AND rel_path = ?`, rootID, rel).Scan(&id)
	return errors.Is(err, sql.ErrNoRows) || (err == nil && id == self)
}

// claim finds a free name for rel (adding " (2)", " (3)"...).
func (n *namer) claim(rootID int64, rootPath, rel string, self int64) (string, bool) {
	dir, name := path.Split(rel)
	cand, renamed := rel, false
	for i := 2; !n.free(rootID, rootPath, cand, self); i++ {
		cand, renamed = dir+withSuffix(name, i), true
	}
	n.taken[fmt.Sprint(rootID, ":", cand)] = true
	return cand, renamed
}

// target names the destination of one item: a root and a rel path.
type target struct {
	root Root
	rel  string
}

func (f *Files) plan(ctx context.Context, owner int64, items []fileItem, dest func(fileItem, int) (target, string)) Plan {
	nm := &namer{ctx: ctx, q: f.DB, taken: map[string]bool{}}
	p := Plan{Items: []Planned{}}
	for i, it := range items {
		pl := Planned{ID: it.ID, From: it.label(), item: it}
		t, problem := dest(it, i)
		if problem == "" && t.root.ID == it.RootID && t.rel == it.Rel {
			problem = "no change"
		}
		if problem == "" {
			problem = canMove(it.abs())
		}
		if problem == "" {
			problem = canCreateIn(filepath.Dir(filepath.Join(t.root.Path, filepath.FromSlash(t.rel))))
		}
		if problem == "" {
			pl.rootID = t.root.ID
			pl.rel, pl.Renamed = nm.claim(t.root.ID, t.root.Path, t.rel, it.ID)
			pl.To = t.root.Name + " / " + pl.rel
			pl.Name = path.Base(pl.rel)
			p.Ready++
		} else {
			pl.Problem = problem
			pl.To, pl.Name = "", path.Base(it.Rel)
		}
		p.Items = append(p.Items, pl)
	}
	return p
}

// MoveRequest moves items into one folder of one of the owner's roots.
type MoveRequest struct {
	IDs    []int64          `json:"ids"`
	RootID int64            `json:"root_id"`
	Folder string           `json:"folder"`
	Names  map[int64]string `json:"names,omitempty"` // file names chosen in the preview
}

func (f *Files) planMove(ctx context.Context, owner int64, req MoveRequest) (Plan, error) {
	roots := &Roots{DB: f.DB}
	root, err := roots.Get(ctx, owner, req.RootID)
	if err != nil {
		return Plan{}, fmt.Errorf("%w: unknown library folder", ErrBadTarget)
	}
	folder, err := cleanFolder(req.Folder)
	if err != nil {
		return Plan{}, err
	}
	items, err := loadItems(ctx, f.DB, owner, req.IDs, liveItem)
	if err != nil {
		return Plan{}, err
	}
	return f.plan(ctx, owner, items, func(it fileItem, _ int) (target, string) {
		name := path.Base(it.Rel)
		if n, ok := req.Names[it.ID]; ok {
			var why string
			if name, why = cleanFileName(n, name); why != "" {
				return target{}, why
			}
		}
		return target{root, path.Join(folder, name)}, ""
	}), nil
}

// PreviewMove shows what Move would do.
func (f *Files) PreviewMove(ctx context.Context, owner int64, req MoveRequest) (Plan, error) {
	return f.planMove(ctx, owner, req)
}

// Move moves items and records it in the history.
func (f *Files) Move(ctx context.Context, owner int64, req MoveRequest) (int64, Plan, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	p, err := f.planMove(ctx, owner, req)
	if err != nil {
		return 0, p, err
	}
	dest := "the top of the folder"
	if folder, _ := cleanFolder(req.Folder); folder != "" {
		dest = folder
	}
	op, err := f.apply(ctx, owner, OpMove, fmt.Sprintf("Moved %s to %s", plural(p.Ready, "item", "items"), dest), p)
	return op, p, err
}

// RenameRequest renames items with a pattern, or with names from the preview.
type RenameRequest struct {
	IDs     []int64          `json:"ids"`
	Pattern string           `json:"pattern"`
	Names   map[int64]string `json:"names,omitempty"`
}

// Rename pattern tokens.
const RenameTokens = "{name} original name, {date} 2024-05-03, {time} 14-05-09, {n} 001, 002…"

func expandPattern(pattern string, it fileItem, n, total int) string {
	base := strings.TrimSuffix(path.Base(it.Rel), path.Ext(it.Rel))
	date, clock := "", ""
	if t, err := time.Parse("2006-01-02T15:04:05", it.Local); err == nil {
		date, clock = t.Format("2006-01-02"), t.Format("15-04-05")
	}
	width := max(3, len(fmt.Sprint(total)))
	r := strings.NewReplacer("{name}", base, "{date}", date, "{time}", clock, "{n}", fmt.Sprintf("%0*d", width, n))
	return strings.TrimSpace(r.Replace(pattern)) + path.Ext(it.Rel)
}

func (f *Files) planRename(ctx context.Context, owner int64, req RenameRequest) (Plan, error) {
	items, err := loadItems(ctx, f.DB, owner, req.IDs, liveItem)
	if err != nil {
		return Plan{}, err
	}
	if strings.TrimSpace(req.Pattern) == "" && len(req.Names) == 0 {
		return Plan{}, fmt.Errorf("%w: enter a pattern", ErrBadTarget)
	}
	roots := map[int64]Root{}
	return f.plan(ctx, owner, items, func(it fileItem, i int) (target, string) {
		root, ok := roots[it.RootID]
		if !ok {
			root = Root{ID: it.RootID, Path: it.RootPath, Name: it.RootName}
			roots[it.RootID] = root
		}
		old := path.Base(it.Rel)
		name := expandPattern(req.Pattern, it, i+1, len(items))
		if n, ok := req.Names[it.ID]; ok {
			name = n
		}
		name, why := cleanFileName(name, old)
		if why != "" {
			return target{}, why
		}
		return target{root, path.Join(path.Dir(it.Rel), name)}, ""
	}), nil
}

func (f *Files) PreviewRename(ctx context.Context, owner int64, req RenameRequest) (Plan, error) {
	return f.planRename(ctx, owner, req)
}

func (f *Files) Rename(ctx context.Context, owner int64, req RenameRequest) (int64, Plan, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	p, err := f.planRename(ctx, owner, req)
	if err != nil {
		return 0, p, err
	}
	op, err := f.apply(ctx, owner, OpRename, "Renamed "+plural(p.Ready, "item", "items"), p)
	return op, p, err
}

// place is where a file is (or was): the history's before/after state.
type place struct {
	Root int64  `json:"root"`
	Rel  string `json:"rel"`
}

// apply performs the ready items of p and records the operation. Items that
// fail on disk are reported in p and skipped.
func (f *Files) apply(ctx context.Context, owner int64, kind, summary string, p Plan) (int64, error) {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	op, err := newOp(ctx, tx, owner, kind, summary)
	if err != nil {
		return 0, err
	}
	rootPaths := map[int64]string{}
	for i := range p.Items {
		pl := &p.Items[i]
		if pl.Problem != "" {
			continue
		}
		rp, ok := rootPaths[pl.rootID]
		if !ok {
			if err := tx.QueryRowContext(ctx, `SELECT path FROM library_roots WHERE id=?`, pl.rootID).Scan(&rp); err != nil {
				return 0, err
			}
			rootPaths[pl.rootID] = rp
		}
		src, dst := pl.item.abs(), filepath.Join(rp, filepath.FromSlash(pl.rel))
		if err := moveWithSidecar(src, dst); err != nil {
			pl.Problem = err.Error()
			p.Ready--
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE media SET root_id=?, rel_path=? WHERE id=?`, pl.rootID, pl.rel, pl.ID); err != nil {
			moveWithSidecar(dst, src) // keep disk and index in step
			return 0, err
		}
		if err := op.add(ctx, pl.ID, place{pl.item.RootID, pl.item.Rel}, place{pl.rootID, pl.rel}); err != nil {
			return 0, err
		}
	}
	id, err := op.finish(ctx)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// moveWithSidecar moves a media file and its XMP sidecar, if any.
func moveWithSidecar(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create folder: %w", err)
	}
	if err := moveFile(src, dst); err != nil {
		return err
	}
	ss, ds := metawrite.SidecarPath(src), metawrite.SidecarPath(dst)
	if _, err := os.Lstat(ss); err == nil {
		if err := moveFile(ss, ds); err != nil {
			moveFile(dst, src)
			return fmt.Errorf("sidecar: %w", err)
		}
	}
	return nil
}

// moveFile renames src to dst, copying across file systems. It never
// overwrites dst.
func moveFile(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s already exists", filepath.Base(dst))
	}
	err := os.Rename(src, dst)
	if err == nil || !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := copyFile(src, dst); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Same mtime, so the index (size + mtime) still matches.
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

// undoPlaces moves each item back to its "before" place (used for moves,
// renames and restores). A taken name gets a number added.
func (f *Files) undoPlaces(ctx context.Context, tx *sql.Tx, owner int64, items []opItem) []string {
	var problems []string
	nm := &namer{ctx: ctx, q: tx, taken: map[string]bool{}}
	for _, it := range items {
		var before, after place
		json.Unmarshal(it.before, &before)
		json.Unmarshal(it.after, &after)
		cur, err := loadItems(ctx, tx, owner, []int64{it.media}, "1")
		if err != nil || len(cur) == 0 {
			problems = append(problems, fmt.Sprintf("item %d no longer exists", it.media))
			continue
		}
		c := cur[0]
		if c.RootID != after.Root || c.Rel != after.Rel {
			problems = append(problems, c.label()+": moved since")
			continue
		}
		var rootPath string
		if err := tx.QueryRowContext(ctx, `SELECT path FROM library_roots WHERE id=? AND owner_id=?`, before.Root, owner).Scan(&rootPath); err != nil {
			problems = append(problems, c.label()+": its old library folder was removed")
			continue
		}
		rel, _ := nm.claim(before.Root, rootPath, before.Rel, c.ID)
		dst := filepath.Join(rootPath, filepath.FromSlash(rel))
		if why := canMove(c.abs()); why != "" {
			problems = append(problems, c.label()+": "+why)
			continue
		}
		if err := moveWithSidecar(c.abs(), dst); err != nil {
			problems = append(problems, c.label()+": "+err.Error())
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE media SET root_id=?, rel_path=?, missing=0, trashed_at=NULL, trash_from=NULL WHERE id=?`,
			before.Root, rel, c.ID); err != nil {
			moveWithSidecar(dst, c.abs())
			problems = append(problems, c.label()+": "+err.Error())
		} else {
			tidyTrash(c.abs())
		}
	}
	return problems
}

// CanRemove explains why the file at abs can't be moved or deleted, or "".
func CanRemove(abs string) string { return canMove(abs) }
