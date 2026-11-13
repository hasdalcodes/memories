package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"memories/internal/metadata"
	"memories/internal/metawrite"
	"memories/internal/testmedia"
	"memories/internal/trips"
)

type fileFixture struct {
	t      *testing.T
	ctx    context.Context
	d      *sql.DB
	owner  int64
	a, b   Root
	files  *Files
	writer *MetaWriter
	scan   *Scanner
	ids    map[string]int64
}

func newFileFixture(t *testing.T) *fileFixture {
	t.Helper()
	d, owner := setup(t)
	f := &fileFixture{t: t, ctx: context.Background(), d: d, owner: owner, ids: map[string]int64{}}
	dirA, dirB := t.TempDir(), t.TempDir()
	day := time.Date(2023, 5, 3, 10, 0, 0, 0, time.UTC)
	f.must(testmedia.WriteJPEG(filepath.Join(dirA, "a.jpg"), 16, 16, testmedia.EXIF{Make: "Canon", Taken: day}, day))
	f.must(testmedia.WriteJPEG(filepath.Join(dirA, "b.jpg"), 16, 16, testmedia.EXIF{Taken: day.Add(time.Hour)}, day))
	f.must(os.WriteFile(filepath.Join(dirA, "x.dng"), []byte("raw"), 0o644))
	f.must(os.WriteFile(filepath.Join(dirA, "x.dng.xmp"), []byte(""), 0o644))
	f.must(os.Chtimes(filepath.Join(dirA, "x.dng"), day, day))
	roots := &Roots{DB: d}
	var err error
	f.a, err = roots.Add(f.ctx, owner, dirA, "A")
	f.must(err)
	f.b, err = roots.Add(f.ctx, owner, dirB, "B")
	f.must(err)
	f.scan = &Scanner{DB: d, Log: quiet, DefaultTZ: time.UTC}
	f.rescan()
	f.writer = NewMetaWriter(d, quiet)
	f.files = &Files{DB: d, Trips: trips.DefaultParams, Writer: f.writer}
	return f
}

func (f *fileFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fileFixture) rescan() {
	f.t.Helper()
	_, err := f.scan.Scan(f.ctx, f.a, func(float64) {})
	f.must(err)
	rows, err := f.d.Query(`SELECT id, rel_path FROM media`)
	f.must(err)
	defer rows.Close()
	for rows.Next() {
		var id int64
		var rel string
		rows.Scan(&id, &rel)
		f.ids[filepath.Base(rel)] = id
	}
}

// where returns root id and rel path of an item.
func (f *fileFixture) where(id int64) (int64, string) {
	f.t.Helper()
	var root int64
	var rel string
	f.must(f.d.QueryRow(`SELECT root_id, rel_path FROM media WHERE id=?`, id).Scan(&root, &rel))
	return root, rel
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestMoveRenameDeleteUndo(t *testing.T) {
	f := newFileFixture(t)
	a, b, x := f.ids["a.jpg"], f.ids["b.jpg"], f.ids["x.dng"]

	// A file already sitting at the target gets the new one numbered.
	f.must(os.MkdirAll(filepath.Join(f.b.Path, "2023", "May"), 0o755))
	f.must(os.WriteFile(filepath.Join(f.b.Path, "2023", "May", "b.jpg"), []byte("other"), 0o644))
	req := MoveRequest{IDs: []int64{a, b, x}, RootID: f.b.ID, Folder: "2023/May"}
	p, err := f.files.PreviewMove(f.ctx, f.owner, req)
	f.must(err)
	if p.Ready != 3 {
		t.Fatalf("preview %+v", p)
	}
	byID := map[int64]Planned{}
	for _, it := range p.Items {
		byID[it.ID] = it
	}
	if !byID[b].Renamed || byID[b].Name != "b (2).jpg" || byID[a].Renamed {
		t.Errorf("clash handling %+v", p.Items)
	}
	if exists(filepath.Join(f.b.Path, "2023", "May", "a.jpg")) {
		t.Fatal("preview moved files")
	}
	// The user renames one in the preview.
	req.Names = map[int64]string{a: "first.jpg"}
	moveOp, _, err := f.files.Move(f.ctx, f.owner, req)
	f.must(err)
	for _, name := range []string{"first.jpg", "b (2).jpg", "x.dng", "x.dng.xmp", "b.jpg"} {
		if !exists(filepath.Join(f.b.Path, "2023", "May", name)) {
			t.Errorf("%s not in target", name)
		}
	}
	if exists(filepath.Join(f.a.Path, "a.jpg")) || exists(filepath.Join(f.a.Path, "x.dng.xmp")) {
		t.Error("source files left behind")
	}
	if root, rel := f.where(a); root != f.b.ID || rel != "2023/May/first.jpg" {
		t.Errorf("index not updated: %d %s", root, rel)
	}

	// Bad names are refused per item.
	p, err = f.files.PreviewRename(f.ctx, f.owner, RenameRequest{IDs: []int64{a}, Names: map[int64]string{a: "a.png"}})
	f.must(err)
	if p.Ready != 0 || !strings.Contains(p.Items[0].Problem, "extension") {
		t.Errorf("extension change allowed: %+v", p.Items)
	}
	renameOp, p, err := f.files.Rename(f.ctx, f.owner, RenameRequest{IDs: []int64{a, b}, Pattern: "{date}_{n}"})
	f.must(err)
	if _, rel := f.where(a); rel != "2023/May/2023-05-03_001.jpg" {
		t.Errorf("pattern rename: %s (%+v)", rel, p.Items)
	}

	// Undoing the move needs the later rename undone first.
	if _, err := f.files.Undo(f.ctx, f.owner, moveOp, false); !errors.Is(err, ErrLaterChanges) {
		t.Fatalf("undo without later: %v", err)
	}
	later, err := LaterChanges(f.ctx, f.d, f.owner, moveOp)
	f.must(err)
	if len(later) != 1 || later[0].ID != renameOp {
		t.Fatalf("later = %+v", later)
	}
	res, err := f.files.Undo(f.ctx, f.owner, moveOp, true)
	f.must(err)
	if !reflect.DeepEqual(res.Undone, []int64{renameOp, moveOp}) || len(res.Problems) != 0 {
		t.Fatalf("undo %+v", res)
	}
	for _, name := range []string{"a.jpg", "b.jpg", "x.dng", "x.dng.xmp"} {
		if !exists(filepath.Join(f.a.Path, name)) {
			t.Errorf("%s not back", name)
		}
	}
	if root, rel := f.where(a); root != f.a.ID || rel != "a.jpg" {
		t.Errorf("index not back: %d %s", root, rel)
	}
	if _, err := f.files.Undo(f.ctx, f.owner, moveOp, true); !errors.Is(err, ErrOpUndone) {
		t.Errorf("double undo: %v", err)
	}

	// Delete -> trash -> undo -> delete -> empty.
	delOp, p, err := f.files.Delete(f.ctx, f.owner, []int64{a, x})
	f.must(err)
	if p.Ready != 2 || exists(filepath.Join(f.a.Path, "a.jpg")) {
		t.Fatalf("delete %+v", p)
	}
	trash, total, err := Trash(f.ctx, f.d, f.owner)
	f.must(err)
	if len(trash) != 2 || total == 0 || trash[0].From == "" {
		t.Fatalf("trash %+v", trash)
	}
	var missing int
	f.d.QueryRow(`SELECT count(*) FROM media WHERE missing=1`).Scan(&missing)
	if missing != 2 {
		t.Errorf("trashed items still visible: %d", missing)
	}
	// A rescan neither revives nor duplicates trashed items.
	f.rescan()
	f.d.QueryRow(`SELECT count(*) FROM media`).Scan(&missing)
	if missing != 3 {
		t.Errorf("rows after rescan: %d", missing)
	}
	_, err = f.files.Undo(f.ctx, f.owner, delOp, false)
	f.must(err)
	if !exists(filepath.Join(f.a.Path, "a.jpg")) || !exists(filepath.Join(f.a.Path, "x.dng.xmp")) {
		t.Fatal("undo delete did not restore")
	}
	delOp, _, err = f.files.Delete(f.ctx, f.owner, []int64{a})
	f.must(err)
	n, freed, err := f.files.EmptyTrash(f.ctx, f.owner, nil)
	f.must(err)
	if n != 1 || freed == 0 || exists(filepath.Join(f.a.Path, TrashDir)) {
		t.Errorf("empty: %d %d", n, freed)
	}
	var lost string
	f.d.QueryRow(`SELECT COALESCE(lost,'') FROM operations WHERE id=?`, delOp).Scan(&lost)
	if lost == "" {
		t.Error("undo still offered after emptying the trash")
	}
	var lostErr *LostError
	if _, err := f.files.Undo(f.ctx, f.owner, delOp, true); !errors.As(err, &lostErr) {
		t.Errorf("undo lost op: %v", err)
	}
}

func TestReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	f := newFileFixture(t)
	f.must(os.Chmod(f.a.Path, 0o555))
	t.Cleanup(func() { os.Chmod(f.a.Path, 0o755) })
	p, err := f.files.PreviewDelete(f.ctx, f.owner, []int64{f.ids["a.jpg"]})
	f.must(err)
	if p.Ready != 0 || !strings.Contains(p.Items[0].Problem, "permission") {
		t.Errorf("read-only folder: %+v", p.Items)
	}
}

func TestMetadataWritten(t *testing.T) {
	f := newFileFixture(t)
	a, x := f.ids["a.jpg"], f.ids["x.dng"]
	aPath := filepath.Join(f.a.Path, "a.jpg")

	set := "2022-12-24T18:30:00"
	tz := "Europe/Paris"
	plan, err := f.files.PreviewMeta(f.ctx, f.owner, MetaRequest{IDs: []int64{a}, SetDate: &set, TZ: &tz})
	f.must(err)
	if len(plan) != 1 || plan[0].New != "2022-12-24T18:30:00 Europe/Paris" {
		t.Fatalf("plan %+v", plan)
	}
	dateOp, _, err := f.files.UpdateMeta(f.ctx, f.owner, MetaRequest{IDs: []int64{a}, SetDate: &set, TZ: &tz})
	f.must(err)
	title := "Christmas"
	_, _, err = f.files.UpdateMeta(f.ctx, f.owner, MetaRequest{IDs: []int64{a, x}, Title: &title})
	f.must(err)
	_, err = f.files.EditTags(f.ctx, f.owner, []int64{a, x}, []string{"family", "winter"}, nil)
	f.must(err)
	if pending, _, _ := MetaStatus(f.ctx, f.d, f.owner); pending != 2 {
		t.Errorf("pending = %d", pending)
	}
	f.writer.Drain(f.ctx)
	if pending, failed, _ := MetaStatus(f.ctx, f.d, f.owner); pending != 0 || failed != 0 {
		t.Fatalf("after drain pending=%d failed=%d", pending, failed)
	}
	raw, err := metadata.ReadPhoto(aPath, "image/jpeg")
	f.must(err)
	if raw.Wall.Format("2006-01-02T15:04:05") != set || raw.Make != "Canon" {
		t.Errorf("EXIF after write: %v %q", raw.Wall, raw.Make)
	}
	if p, _, _ := metawrite.Read(aPath, "image/jpeg"); p.Title != "Christmas" || !reflect.DeepEqual(p.Keywords, []string{"family", "winter"}) {
		t.Errorf("XMP after write: %+v", p)
	}
	if p, _, _ := metawrite.Read(filepath.Join(f.a.Path, "x.dng"), "image/x-adobe-dng"); p.Title != "Christmas" {
		t.Errorf("sidecar after write: %+v", p)
	}
	// The index matches the rewritten file: a rescan changes nothing.
	st, err := f.scan.Scan(f.ctx, f.a, func(float64) {})
	f.must(err)
	if st.Updated != 0 {
		t.Errorf("rescan re-read %d files", st.Updated)
	}

	// Lightroom swaps a keyword in the file: the tag follows.
	kw := []string{"family", "snow"}
	_, err = metawrite.Write(aPath, "image/jpeg", metawrite.Change{Keywords: &kw})
	f.must(err)
	later := time.Now().Add(time.Minute)
	os.Chtimes(aPath, later, later)
	// darktable edits the sidecar only.
	desc := "from darktable"
	_, err = metawrite.Write(filepath.Join(f.a.Path, "x.dng"), "image/x-adobe-dng", metawrite.Change{Description: &desc})
	f.must(err)
	os.Chtimes(filepath.Join(f.a.Path, "x.dng.xmp"), later, later)
	f.rescan()
	if tags, _ := itemTags(f.ctx, f.d, a); !reflect.DeepEqual(tags, []string{"family", "snow"}) {
		t.Errorf("tags after rescan: %v", tags)
	}
	var gotDesc sql.NullString
	f.d.QueryRow(`SELECT description FROM media WHERE id=?`, x).Scan(&gotDesc)
	if gotDesc.String != desc {
		t.Errorf("sidecar change not picked up: %q", gotDesc.String)
	}
	var local string
	f.d.QueryRow(`SELECT taken_local FROM media WHERE id=?`, a).Scan(&local)
	if local != set {
		t.Errorf("edited date lost on rescan: %s", local)
	}

	// Undo the date: index and file go back.
	_, err = f.files.Undo(f.ctx, f.owner, dateOp, true)
	f.must(err)
	f.writer.Drain(f.ctx)
	raw, _ = metadata.ReadPhoto(aPath, "image/jpeg")
	if raw.Wall.Format("2006-01-02T15:04:05") != "2023-05-03T10:00:00" {
		t.Errorf("date after undo: %v", raw.Wall)
	}
}

func TestEditCopy(t *testing.T) {
	f := newFileFixture(t)
	f.files.Index = f.scan.IndexOne
	a := f.ids["a.jpg"]
	_, err := f.files.EditTags(f.ctx, f.owner, []int64{a}, []string{"keep"}, nil)
	f.must(err)
	res, err := f.d.Exec(`INSERT INTO albums(owner_id, name) VALUES (?, 'Trip')`, f.owner)
	f.must(err)
	album, _ := res.LastInsertId()
	f.d.Exec(`INSERT INTO album_items(album_id, media_id) VALUES (?,?)`, album, a)
	f.d.Exec(`UPDATE media SET lat=1.5, lon=2.5, gps_source='manual' WHERE id=?`, a)

	copyRender := func(src, mime, dst string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	}
	op, newID, err := f.files.EditCopy(f.ctx, f.owner, a, ".jpg", copyRender)
	f.must(err)
	_, rel := f.where(newID)
	if rel != "a-edit.jpg" {
		t.Errorf("copy name %s", rel)
	}
	_, newID2, err := f.files.EditCopy(f.ctx, f.owner, a, ".jpg", copyRender)
	f.must(err)
	if _, rel := f.where(newID2); rel != "a-edit (2).jpg" {
		t.Errorf("second copy name %s", rel)
	}
	var lat float64
	var src string
	var n int
	f.d.QueryRow(`SELECT lat, gps_source FROM media WHERE id=?`, newID).Scan(&lat, &src)
	f.d.QueryRow(`SELECT count(*) FROM album_items WHERE media_id=?`, newID).Scan(&n)
	if tags, _ := itemTags(f.ctx, f.d, newID); lat != 1.5 || src != "manual" || n != 1 || len(tags) != 1 {
		t.Errorf("copy lost data: lat=%v src=%s albums=%d tags=%v", lat, src, n, tags)
	}
	f.writer.Drain(f.ctx)
	raw, _ := metadata.ReadPhoto(filepath.Join(f.a.Path, "a-edit.jpg"), "image/jpeg")
	if !raw.HasGPS || raw.Lat != 1.5 {
		t.Errorf("copy file location %+v", raw)
	}
	// Undo puts the copy in the trash; the original is untouched.
	_, err = f.files.Undo(f.ctx, f.owner, op, false)
	f.must(err)
	if exists(filepath.Join(f.a.Path, "a-edit.jpg")) || !exists(filepath.Join(f.a.Path, "a.jpg")) {
		t.Error("undo of edit")
	}
	if items, _, _ := Trash(f.ctx, f.d, f.owner); len(items) != 1 || items[0].Name != "a-edit.jpg" {
		t.Errorf("trash after undo %+v", items)
	}
}
