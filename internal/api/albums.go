package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mattn/go-sqlite3"
)

const maxBulk = 10000

func (s *Server) albumRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("GET /api/v1/albums", s.listAlbums)
	authed("POST /api/v1/albums", s.createAlbum)
	authed("PATCH /api/v1/albums/{id}", s.updateAlbum)
	authed("DELETE /api/v1/albums/{id}", s.deleteAlbum)
	authed("POST /api/v1/albums/{id}/items", s.addAlbumItems)
	authed("POST /api/v1/albums/{id}/items/remove", s.removeAlbumItems)

	authed("GET /api/v1/tags", s.listTags)
	authed("PATCH /api/v1/tags/{id}", s.renameTag)
	authed("DELETE /api/v1/tags/{id}", s.deleteTag)
	authed("POST /api/v1/media/tags", s.editTags)
}

type album struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Count     int    `json:"count"`
	CoverID   *int64 `json:"cover_id"`
	CreatedAt int64  `json:"created_at"`
	Shared    int    `json:"shared_with"` // accounts it is shared with
}

func cleanName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || utf8.RuneCountInString(n) > 100 {
		return "", errors.New("name must be 1-100 characters")
	}
	return n, nil
}

func (s *Server) listAlbums(w http.ResponseWriter, r *http.Request) {
	// Cover: the chosen one if still present, else the newest item.
	rows, err := s.DB.QueryContext(r.Context(), `SELECT a.id, a.name, a.created_at,
		(SELECT count(*) FROM album_items ai JOIN media m ON m.id = ai.media_id WHERE ai.album_id = a.id AND m.missing = 0),
		COALESCE(a.cover_media_id, (SELECT m.id FROM album_items ai JOIN media m ON m.id = ai.media_id
			WHERE ai.album_id = a.id AND m.missing = 0 ORDER BY m.taken_at_utc DESC LIMIT 1)),
		(SELECT count(*) FROM album_shares s WHERE s.album_id = a.id)
		FROM albums a WHERE a.owner_id = ? ORDER BY a.created_at DESC, a.id DESC`, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	out := []album{}
	for rows.Next() {
		var a album
		if err := rows.Scan(&a.ID, &a.Name, &a.CreatedAt, &a.Count, &a.CoverID, &a.Shared); err != nil {
			s.internal(w, err)
			return
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createAlbum(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string  `json:"name"`
		MediaIDs []int64 `json:"media_ids"` // optional initial items
	}
	if !decode(w, r, &body) {
		return
	}
	name, err := cleanName(body.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	owner := uid(r)
	if !s.checkOwned(w, r, owner, body.MediaIDs) {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO albums(owner_id, name, created_at) VALUES (?,?,?)`, owner, name, now)
	if err != nil {
		s.internal(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := insertItems(tx, id, body.MediaIDs, now); err != nil {
		s.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, album{ID: id, Name: name, Count: len(dedupe(body.MediaIDs)), CreatedAt: now})
}

// ownAlbum checks album {id} belongs to the caller.
func (s *Server) ownAlbum(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return 0, false
	}
	var n int
	if err := s.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM albums WHERE id=? AND owner_id=?`, id, uid(r)).Scan(&n); err != nil {
		s.internal(w, err)
		return 0, false
	}
	if n == 0 {
		writeErr(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

func (s *Server) updateAlbum(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ownAlbum(w, r)
	if !ok {
		return
	}
	var body struct {
		Name    *string `json:"name"`
		CoverID *int64  `json:"cover_id"` // 0 resets to automatic
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Name != nil {
		name, err := cleanName(*body.Name)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, err := s.DB.ExecContext(r.Context(), `UPDATE albums SET name=? WHERE id=?`, name, id); err != nil {
			s.internal(w, err)
			return
		}
	}
	if body.CoverID != nil {
		var cover any
		if *body.CoverID != 0 {
			var n int
			s.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM album_items WHERE album_id=? AND media_id=?`, id, *body.CoverID).Scan(&n)
			if n == 0 {
				writeErr(w, http.StatusBadRequest, "cover must be an item in the album")
				return
			}
			cover = *body.CoverID
		}
		if _, err := s.DB.ExecContext(r.Context(), `UPDATE albums SET cover_media_id=? WHERE id=?`, cover, id); err != nil {
			s.internal(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteAlbum removes the album only; its photos stay in the library.
func (s *Server) deleteAlbum(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ownAlbum(w, r)
	if !ok {
		return
	}
	if _, err := s.DB.ExecContext(r.Context(), `DELETE FROM albums WHERE id=?`, id); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type idsBody struct {
	MediaIDs []int64 `json:"media_ids"`
}

func (s *Server) addAlbumItems(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ownAlbum(w, r)
	if !ok {
		return
	}
	var body idsBody
	if !decode(w, r, &body) || !s.checkOwned(w, r, uid(r), body.MediaIDs) {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer tx.Rollback()
	if err := insertItems(tx, id, body.MediaIDs, time.Now().Unix()); err != nil {
		s.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeAlbumItems(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ownAlbum(w, r)
	if !ok {
		return
	}
	var body idsBody
	if !decode(w, r, &body) {
		return
	}
	if len(body.MediaIDs) > maxBulk {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("at most %d items per request", maxBulk))
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer tx.Rollback()
	for _, m := range body.MediaIDs {
		if _, err := tx.Exec(`DELETE FROM album_items WHERE album_id=? AND media_id=?`, id, m); err != nil {
			s.internal(w, err)
			return
		}
	}
	// A removed cover falls back to automatic.
	tx.Exec(`UPDATE albums SET cover_media_id=NULL WHERE id=? AND cover_media_id NOT IN (SELECT media_id FROM album_items WHERE album_id=?)`, id, id)
	if err := tx.Commit(); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func insertItems(tx *sql.Tx, album int64, ids []int64, now int64) error {
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO album_items(album_id, media_id, added_at) VALUES (?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, m := range ids {
		if _, err := stmt.Exec(album, m, now); err != nil {
			return err
		}
	}
	return nil
}

func dedupe(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := ids[:0:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// checkOwned rejects the request unless every id is the caller's media.
func (s *Server) checkOwned(w http.ResponseWriter, r *http.Request, owner int64, ids []int64) bool {
	ids = dedupe(ids)
	if len(ids) > maxBulk {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("at most %d items per request", maxBulk))
		return false
	}
	n, err := countOwned(r.Context(), s.DB, owner, ids)
	if err != nil {
		s.internal(w, err)
		return false
	}
	if n != len(ids) {
		writeErr(w, http.StatusBadRequest, "some media ids don't exist or aren't yours")
		return false
	}
	return true
}

func countOwned(ctx context.Context, db *sql.DB, owner int64, ids []int64) (int, error) {
	total := 0
	for start := 0; start < len(ids); start += 500 { // stay well under SQLite's variable limit
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{owner}
		for _, id := range chunk {
			args = append(args, id)
		}
		var n int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM media m JOIN library_roots r ON r.id = m.root_id
			WHERE r.owner_id = ? AND m.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...).Scan(&n)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

type tagCount struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (s *Server) tagCounts(r *http.Request, owner int64) ([]tagCount, error) {
	rows, err := s.DB.QueryContext(r.Context(), `SELECT t.id, t.name, count(m.id) FROM tags t
		LEFT JOIN media_tags mt ON mt.tag_id = t.id LEFT JOIN media m ON m.id = mt.media_id AND m.missing = 0
		WHERE t.owner_id = ? GROUP BY t.id ORDER BY t.name COLLATE NOCASE`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []tagCount{}
	for rows.Next() {
		var t tagCount
		if err := rows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.tagCounts(r, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tags)
}

// editTags adds and/or removes tags (by name) on many items at once. Tags are
// created on first use; tags left with no items are kept (delete explicitly).
func (s *Server) editTags(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MediaIDs []int64  `json:"media_ids"`
		Add      []string `json:"add"`
		Remove   []string `json:"remove"`
	}
	if !decode(w, r, &body) {
		return
	}
	owner := uid(r)
	if !s.checkOwned(w, r, owner, body.MediaIDs) {
		return
	}
	clean := func(names []string) ([]string, bool) {
		var out []string
		for _, n := range names {
			c, err := cleanName(n)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "tag "+err.Error())
				return nil, false
			}
			out = append(out, c)
		}
		return out, true
	}
	add, ok := clean(body.Add)
	if !ok {
		return
	}
	remove, ok := clean(body.Remove)
	if !ok {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer tx.Rollback()
	for _, name := range add {
		var tagID int64
		err := tx.QueryRow(`SELECT id FROM tags WHERE owner_id=? AND name=?`, owner, name).Scan(&tagID)
		if errors.Is(err, sql.ErrNoRows) {
			res, ierr := tx.Exec(`INSERT INTO tags(owner_id, name) VALUES (?,?)`, owner, name)
			if ierr != nil {
				s.internal(w, ierr)
				return
			}
			tagID, _ = res.LastInsertId()
		} else if err != nil {
			s.internal(w, err)
			return
		}
		for _, m := range body.MediaIDs {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO media_tags(media_id, tag_id) VALUES (?,?)`, m, tagID); err != nil {
				s.internal(w, err)
				return
			}
		}
	}
	for _, name := range remove {
		for _, m := range body.MediaIDs {
			if _, err := tx.Exec(`DELETE FROM media_tags WHERE media_id=? AND tag_id=(SELECT id FROM tags WHERE owner_id=? AND name=?)`,
				m, owner, name); err != nil {
				s.internal(w, err)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) renameTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	name, err := cleanName(body.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE tags SET name=? WHERE id=? AND owner_id=?`, name, id, uid(r))
	var se sqlite3.Error
	if errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintUnique {
		writeErr(w, http.StatusConflict, "a tag with that name already exists")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	res, err := s.DB.ExecContext(r.Context(), `DELETE FROM tags WHERE id=? AND owner_id=?`, id, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
