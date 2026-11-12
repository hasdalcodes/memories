package library

import (
	"context"
	"database/sql"
	"path/filepath"
	"runtime"
	"sync"
)

// ThumbItem is one media file to render.
type ThumbItem struct {
	ID       int64
	Path     string
	Kind     string
	Mime     string
	Duration float64
}

// Renderer produces thumbnails (implemented by thumbs.Service; faked in tests).
type Renderer interface {
	Render(ctx context.Context, it ThumbItem) error
	// Dimensions returns a photo's displayed size from its header.
	Dimensions(path, mime string) (w, h int, err error)
}

// RenderPending renders thumbnails for owner's items with thumb_status
// 'pending', and fills width/height where metadata had none. Failures are
// recorded per item (thumb_status='error') and don't stop the job.
func RenderPending(ctx context.Context, db *sql.DB, owner int64, r Renderer, workers int, progress func(float64)) (ok, failed int, err error) {
	rows, err := db.QueryContext(ctx, `SELECT m.id, rt.path, m.rel_path, m.kind, m.mime, m.duration, m.width
		FROM media m JOIN library_roots rt ON rt.id = m.root_id
		WHERE rt.owner_id=? AND m.thumb_status='pending' AND m.missing=0`, owner)
	if err != nil {
		return 0, 0, err
	}
	type job struct {
		it       ThumbItem
		hasWidth bool
	}
	var todo []job
	for rows.Next() {
		var j job
		var root, rel string
		var mime sql.NullString
		var dur sql.NullFloat64
		var w sql.NullInt64
		if err := rows.Scan(&j.it.ID, &root, &rel, &j.it.Kind, &mime, &dur, &w); err != nil {
			rows.Close()
			return 0, 0, err
		}
		j.it.Path = filepath.Join(root, filepath.FromSlash(rel))
		j.it.Mime, j.it.Duration, j.hasWidth = mime.String, dur.Float64, w.Valid
		todo = append(todo, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if len(todo) == 0 {
		progress(1)
		return 0, 0, nil
	}

	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	in := make(chan job)
	var mu sync.Mutex // guards counters + progress
	var wg sync.WaitGroup
	done := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range in {
				status := "ok"
				if rerr := r.Render(ctx, j.it); rerr != nil {
					status = "error"
				}
				if status == "ok" && !j.hasWidth && j.it.Kind == "photo" {
					if w, h, derr := r.Dimensions(j.it.Path, j.it.Mime); derr == nil && w > 0 {
						db.ExecContext(ctx, `UPDATE media SET width=?, height=? WHERE id=?`, w, h, j.it.ID)
					}
				}
				db.ExecContext(ctx, `UPDATE media SET thumb_status=? WHERE id=?`, status, j.it.ID)
				mu.Lock()
				done++
				if status == "ok" {
					ok++
				} else {
					failed++
				}
				progress(float64(done) / float64(len(todo)))
				mu.Unlock()
			}
		}()
	}
	for _, j := range todo {
		select {
		case in <- j:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(in)
	wg.Wait()
	return ok, failed, ctx.Err()
}
