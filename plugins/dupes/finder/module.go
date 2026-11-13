package finder

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"time"

	"memories/pkg/pluginapi"
)

//go:embed web
var webFS embed.FS

// Finder is the duplicate-finder module.
type Finder struct {
	h   pluginapi.Host
	db  *sql.DB
	mux *http.ServeMux

	mu   sync.Mutex
	jobs map[int64]int64 // owner -> running hash job
	nb   nbCache
}

func New() *Finder { return &Finder{jobs: map[int64]int64{}} }

var _ pluginapi.Module = (*Finder)(nil)

func (f *Finder) Name() string         { return "dupes" }
func (f *Finder) Version() string      { return "1.0.0" }
func (f *Finder) APIVersion() int      { return pluginapi.APIVersion }
func (f *Finder) Routes() http.Handler { return f.mux }
func (f *Finder) Close() error         { return nil }

func (f *Finder) UI() *pluginapi.UI {
	sub, _ := fs.Sub(webFS, "web")
	return &pluginapi.UI{Label: "Duplicates", Assets: sub, Entry: "app.js"}
}

func (f *Finder) Init(ctx context.Context, h pluginapi.Host) error {
	f.h, f.db = h, h.Store()
	if err := migrate(ctx, f.db); err != nil {
		return err
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /status", f.user(f.status))
	m.HandleFunc("POST /scan", f.user(f.scan))
	m.HandleFunc("GET /groups", f.user(f.groups))
	m.HandleFunc("POST /dismiss", f.user(f.dismiss))
	m.HandleFunc("GET /dismissed", f.user(f.dismissed))
	m.HandleFunc("POST /undismiss", f.user(f.undismiss))
	m.HandleFunc("POST /remove", f.user(f.remove))
	m.HandleFunc("POST /remove-all", f.user(f.removeAll))
	f.mux = m
	return nil
}

type handler func(w http.ResponseWriter, r *http.Request, owner int64)

func (f *Finder) user(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := f.h.CurrentUser(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		h(w, r, owner)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (f *Finder) internal(w http.ResponseWriter, err error) {
	f.h.Logger().Error("dupes", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// library returns the owner's photos and which of them have a current hash.
func (f *Finder) library(ctx context.Context, owner int64) (all []pluginapi.MediaInfo, hashed []Photo, failed int, err error) {
	all, err = f.h.Media(ctx, owner, pluginapi.MediaQuery{Kind: "photo"})
	if err != nil {
		return
	}
	hs, err := loadHashes(ctx, f.db, owner)
	if err != nil {
		return
	}
	for _, m := range all {
		r, ok := hs[m.ID]
		if !ok || r.size != m.Size || r.mtime != m.Mtime {
			continue
		}
		if r.hash == nil {
			failed++
			continue
		}
		hashed = append(hashed, Photo{MediaInfo: m, Hash: *r.hash})
	}
	return
}

func (f *Finder) status(w http.ResponseWriter, r *http.Request, owner int64) {
	all, hashed, failed, err := f.library(r.Context(), owner)
	if err != nil {
		f.internal(w, err)
		return
	}
	out := map[string]any{"photos": len(all), "hashed": len(hashed), "failed": failed,
		"stale": len(all) - len(hashed) - failed, "job": nil, "last_run": nil,
		"default_distance": DefaultDistance, "max_distance": MaxDistance}
	f.mu.Lock()
	if id, ok := f.jobs[owner]; ok {
		out["job"] = id
	}
	f.mu.Unlock()
	var at int64
	if f.db.QueryRowContext(r.Context(), `SELECT finished_at FROM runs WHERE owner_id=?`, owner).Scan(&at) == nil {
		out["last_run"] = at
	}
	writeJSON(w, http.StatusOK, out)
}

// scan hashes every photo that has no current hash, in the background.
func (f *Finder) scan(w http.ResponseWriter, r *http.Request, owner int64) {
	id, err := f.h.StartJob(owner, "dupes", "dupes:"+strconv.FormatInt(owner, 10), func(ctx context.Context, progress func(float64)) error {
		defer func() {
			f.mu.Lock()
			delete(f.jobs, owner)
			f.mu.Unlock()
		}()
		return f.hashAll(ctx, owner, progress)
	})
	if err != nil && !errors.Is(err, pluginapi.ErrBusy) {
		f.internal(w, err)
		return
	}
	f.mu.Lock()
	f.jobs[owner] = id
	f.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]int64{"job": id})
}

type hashed struct {
	m    pluginapi.MediaInfo
	hash *uint64
	why  string
}

func (f *Finder) hashAll(ctx context.Context, owner int64, progress func(float64)) error {
	all, err := f.h.Media(ctx, owner, pluginapi.MediaQuery{Kind: "photo"})
	if err != nil {
		return err
	}
	hs, err := loadHashes(ctx, f.db, owner)
	if err != nil {
		return err
	}
	var todo []pluginapi.MediaInfo
	live := map[int64]bool{}
	for _, m := range all {
		live[m.ID] = true
		if r, ok := hs[m.ID]; !ok || r.size != m.Size || r.mtime != m.Mtime {
			todo = append(todo, m)
		}
	}
	// Forget photos that are gone.
	for id := range hs {
		if !live[id] {
			f.db.ExecContext(ctx, `DELETE FROM hashes WHERE media_id=?`, id)
		}
	}
	in := make(chan pluginapi.MediaInfo)
	out := make(chan hashed)
	var wg sync.WaitGroup
	for range max(1, runtime.NumCPU()) {
		wg.Go(func() {
			for m := range in {
				res := hashed{m: m}
				if img, err := f.h.Thumbnail(ctx, owner, m.ID); err != nil {
					res.why = err.Error()
				} else {
					h := PHash(img)
					res.hash = &h
				}
				select {
				case out <- res:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		defer close(in)
		for _, m := range todo {
			select {
			case in <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(out) }()
	done, failed := 0, 0
	for res := range out {
		if err := saveHash(ctx, f.db, owner, res.m.ID, res.m.Size, res.m.Mtime, res.hash, res.why); err != nil {
			return err
		}
		if res.hash == nil {
			failed++
		}
		done++
		progress(float64(done) / float64(len(todo)))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = f.db.ExecContext(ctx, `INSERT OR REPLACE INTO runs(owner_id, finished_at, hashed, failed) VALUES (?,?,?,?)`,
		owner, time.Now().Unix(), done-failed, failed)
	return err
}

func distanceParam(r *http.Request) int {
	d, err := strconv.Atoi(r.URL.Query().Get("distance"))
	if err != nil {
		return DefaultDistance
	}
	return min(max(d, 0), MaxDistance)
}

// buildGroups groups the owner's hashed photos and marks read-only members.
func (f *Finder) buildGroups(ctx context.Context, owner int64, dist int) ([]Group, error) {
	_, ps, _, err := f.library(ctx, owner)
	if err != nil {
		return nil, err
	}
	dis, err := loadDismissed(ctx, f.db, owner)
	if err != nil {
		return nil, err
	}
	groups := buildGroups(ps, dist, dis, f.nb.get(owner, ps))
	var ids []int64
	for _, g := range groups {
		for _, m := range g.Members {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) > 0 {
		info, err := f.h.Media(ctx, owner, pluginapi.MediaQuery{IDs: ids, CheckWrite: true})
		if err != nil {
			return nil, err
		}
		ro := map[int64]string{}
		for _, m := range info {
			ro[m.ID] = m.ReadOnly
		}
		for gi := range groups {
			for mi := range groups[gi].Members {
				groups[gi].Members[mi].ReadOnly = ro[groups[gi].Members[mi].ID]
			}
		}
	}
	return groups, nil
}

func (f *Finder) groups(w http.ResponseWriter, r *http.Request, owner int64) {
	dist := distanceParam(r)
	groups, err := f.buildGroups(r.Context(), owner, dist)
	if err != nil {
		f.internal(w, err)
		return
	}
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 200 {
		limit = 30
	}
	offset = min(max(offset, 0), len(groups))
	removable, bytes := 0, int64(0)
	for _, g := range groups {
		for _, m := range g.Members {
			if !m.Keeper && m.ReadOnly == "" {
				removable++
				bytes += m.Size
			}
		}
	}
	page := groups[offset:min(offset+limit, len(groups))]
	if page == nil {
		page = []Group{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"distance": dist, "total": len(groups), "removable": removable, "bytes": bytes,
		"offset": offset, "groups": page,
	})
}

// dismiss remembers that the given photos are not duplicates of each other.
func (f *Finder) dismiss(w http.ResponseWriter, r *http.Request, owner int64) {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.IDs) < 2 || len(body.IDs) > 500 {
		writeErr(w, http.StatusBadRequest, "give 2 to 500 photos")
		return
	}
	info, err := f.h.Media(r.Context(), owner, pluginapi.MediaQuery{IDs: body.IDs})
	if err != nil {
		f.internal(w, err)
		return
	}
	if len(info) != len(uniq(body.IDs)) {
		writeErr(w, http.StatusNotFound, "some photos were not found")
		return
	}
	var pairs []pair
	for i, a := range body.IDs {
		for _, b := range body.IDs[i+1:] {
			if a != b {
				pairs = append(pairs, mkPair(a, b))
			}
		}
	}
	if err := dismiss(r.Context(), f.db, owner, pairs); err != nil {
		f.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"pairs": len(pairs)})
}

func uniq(ids []int64) map[int64]bool {
	m := map[int64]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

type dismissedPair struct {
	A       int64  `json:"a"`
	B       int64  `json:"b"`
	AName   string `json:"a_name"`
	BName   string `json:"b_name"`
	Created int64  `json:"created_at"`
}

func (f *Finder) dismissed(w http.ResponseWriter, r *http.Request, owner int64) {
	rows, err := f.db.QueryContext(r.Context(), `SELECT a, b, created_at FROM dismissed WHERE owner_id=? ORDER BY created_at DESC, a, b LIMIT 1000`, owner)
	if err != nil {
		f.internal(w, err)
		return
	}
	var out []dismissedPair
	var ids []int64
	for rows.Next() {
		var p dismissedPair
		if err := rows.Scan(&p.A, &p.B, &p.Created); err != nil {
			rows.Close()
			f.internal(w, err)
			return
		}
		out = append(out, p)
		ids = append(ids, p.A, p.B)
	}
	rows.Close()
	names := map[int64]string{}
	if len(ids) > 0 {
		info, err := f.h.Media(r.Context(), owner, pluginapi.MediaQuery{IDs: ids})
		if err != nil {
			f.internal(w, err)
			return
		}
		for _, m := range info {
			names[m.ID] = m.Path
		}
	}
	// Pairs with a photo that is gone (trashed, deleted) aren't shown.
	list := []dismissedPair{}
	for _, p := range out {
		if a, ok := names[p.A]; ok {
			if b, ok := names[p.B]; ok {
				p.AName, p.BName = a, b
				list = append(list, p)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pairs": list})
}

func (f *Finder) undismiss(w http.ResponseWriter, r *http.Request, owner int64) {
	var body struct {
		Pairs [][2]int64 `json:"pairs"`
	}
	if !decode(w, r, &body) {
		return
	}
	ps := make([]pair, len(body.Pairs))
	for i, p := range body.Pairs {
		ps[i] = mkPair(p[0], p[1])
	}
	if err := undismiss(r.Context(), f.db, owner, ps); err != nil {
		f.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"pairs": len(ps)})
}

func (f *Finder) apply(w http.ResponseWriter, r *http.Request, owner int64, sets []pluginapi.DuplicateSet, dry bool) {
	var keep []pluginapi.DuplicateSet
	for _, s := range sets {
		if len(s.Remove) > 0 {
			keep = append(keep, s)
		}
	}
	res, err := f.h.RemoveDuplicates(r.Context(), owner, keep, dry)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// remove cleans up the given groups (as the user picked them).
func (f *Finder) remove(w http.ResponseWriter, r *http.Request, owner int64) {
	var body struct {
		Sets   []pluginapi.DuplicateSet `json:"sets"`
		DryRun bool                     `json:"dry_run"`
	}
	if !decode(w, r, &body) {
		return
	}
	f.apply(w, r, owner, body.Sets, body.DryRun)
}

// removeAll cleans up every group at the given strictness with its
// suggested choice, or the user's choice for groups in overrides (by group
// key); groups in skip are left alone.
func (f *Finder) removeAll(w http.ResponseWriter, r *http.Request, owner int64) {
	var body struct {
		Distance  *int                              `json:"distance"`
		Overrides map[string]pluginapi.DuplicateSet `json:"overrides"`
		Skip      []int64                           `json:"skip"`
		DryRun    bool                              `json:"dry_run"`
	}
	if !decode(w, r, &body) {
		return
	}
	dist := DefaultDistance
	if body.Distance != nil {
		dist = min(max(*body.Distance, 0), MaxDistance)
	}
	groups, err := f.buildGroups(r.Context(), owner, dist)
	if err != nil {
		f.internal(w, err)
		return
	}
	skip := uniq(body.Skip)
	var sets []pluginapi.DuplicateSet
	for _, g := range groups {
		if skip[g.Key] {
			continue
		}
		if o, ok := body.Overrides[strconv.FormatInt(g.Key, 10)]; ok {
			sets = append(sets, o)
		} else {
			sets = append(sets, g.Suggested())
		}
	}
	f.apply(w, r, owner, sets, body.DryRun)
}
