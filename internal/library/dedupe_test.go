package library

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDedupe(t *testing.T) {
	f := newFileFixture(t)
	a, b := f.ids["a.jpg"], f.ids["b.jpg"]
	// b carries details a lacks; a's date is a guess.
	f.must(f.files.setTestDetails(t, b, a))
	res, err := f.files.Dedupe(f.ctx, f.owner, []DupSet{{Keep: a, Remove: []int64{b}}}, true)
	f.must(err)
	want := DedupeMerged{Tags: 1, Albums: 1, Location: 1, Date: 1, Text: 1}
	if res.Removed != 1 || res.Merged != want || res.Op != 0 || res.Bytes == 0 {
		t.Fatalf("dry run %+v", res)
	}
	if !exists(filepath.Join(f.a.Path, "b.jpg")) {
		t.Fatal("dry run removed a file")
	}

	res, err = f.files.Dedupe(f.ctx, f.owner, []DupSet{{Keep: a, Remove: []int64{b}}}, false)
	f.must(err)
	if res.Removed != 1 || res.Op == 0 || res.Merged != want {
		t.Fatalf("dedupe %+v", res)
	}
	if exists(filepath.Join(f.a.Path, "b.jpg")) {
		t.Fatal("duplicate still in place")
	}
	if got := f.keeperState(a); got != "beach|1|45.5|Lisbon|certain" {
		t.Errorf("kept item took over %q", got)
	}

	if _, err := f.files.Undo(f.ctx, f.owner, res.Op, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(f.a.Path, "b.jpg")) {
		t.Fatal("undo did not restore the duplicate")
	}
	if got := f.keeperState(a); got != "|0||-|uncertain" {
		t.Errorf("after undo %q", got)
	}
	tags, _ := itemTags(f.ctx, f.d, b)
	if !reflect.DeepEqual(tags, []string{"beach"}) {
		t.Errorf("removed item lost its tags: %v", tags)
	}

	// Same item twice is refused; a read-only folder is reported, not removed.
	if _, err := f.files.Dedupe(f.ctx, f.owner, []DupSet{{Keep: a, Remove: []int64{a}}}, true); err == nil {
		t.Error("duplicate ids accepted")
	}
	if os.Getuid() != 0 {
		f.must(os.Chmod(f.a.Path, 0o555))
		defer os.Chmod(f.a.Path, 0o755)
		res, err = f.files.Dedupe(f.ctx, f.owner, []DupSet{{Keep: a, Remove: []int64{b}}}, false)
		f.must(err)
		if res.Removed != 0 || len(res.Problems) != 1 || res.Op != 0 {
			t.Errorf("read-only %+v", res)
		}
	}
}

// setTestDetails gives donor a tag, an album, a location, a title and a
// certain date, and makes keeper's date uncertain.
func (fs *Files) setTestDetails(t *testing.T, donor, keeper int64) error {
	t.Helper()
	db := fs.DB
	var owner int64
	if err := db.QueryRow(`SELECT r.owner_id FROM media m JOIN library_roots r ON r.id=m.root_id WHERE m.id=?`, donor).Scan(&owner); err != nil {
		return err
	}
	for _, q := range []string{
		`INSERT INTO tags(owner_id, name) VALUES (?, 'beach')`,
		`INSERT INTO albums(owner_id, name) VALUES (?, 'Trip')`,
	} {
		if _, err := db.Exec(q, owner); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`INSERT INTO media_tags(media_id, tag_id) SELECT ?, id FROM tags WHERE name='beach'`,
		`INSERT INTO album_items(album_id, media_id) SELECT id, ? FROM albums WHERE name='Trip'`,
		`UPDATE media SET lat=45.5, lon=-9.1, gps_source='manual', city='Lisbon', title='Sea', date_uncertain=0 WHERE id=?`,
	} {
		if _, err := db.Exec(q, donor); err != nil {
			return err
		}
	}
	_, err := db.Exec(`UPDATE media SET date_uncertain=1, lat=NULL, lon=NULL, city=NULL, title=NULL WHERE id=?`, keeper)
	return err
}

func (f *fileFixture) keeperState(id int64) string {
	f.t.Helper()
	tags, err := itemTags(f.ctx, f.d, id)
	f.must(err)
	var albums int
	var lat, city, unc string
	f.must(f.d.QueryRow(`SELECT (SELECT count(*) FROM album_items WHERE media_id=m.id), COALESCE(CAST(lat AS TEXT),''),
		COALESCE(city,'-'), CASE WHEN date_uncertain THEN 'uncertain' ELSE 'certain' END FROM media m WHERE id=?`, id).
		Scan(&albums, &lat, &city, &unc))
	s := ""
	if len(tags) > 0 {
		s = tags[0]
	}
	return s + "|" + string(rune('0'+albums)) + "|" + lat + "|" + city + "|" + unc
}
