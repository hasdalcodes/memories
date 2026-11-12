// Package jobs runs long background tasks (scans, thumbnails, tile downloads)
// and records them in the jobs table (live progress is kept in memory).
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

type Status string

const (
	Queued  Status = "queued"
	Running Status = "running"
	Done    Status = "done"
	Failed  Status = "failed"
)

type Job struct {
	ID       int64   `json:"id"`
	OwnerID  int64   `json:"-"`
	Type     string  `json:"type"`
	Status   Status  `json:"status"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`
	Created  int64   `json:"created_at"`
}

// Progress reports completion in [0,1]. It only updates memory (never the
// database), so it is safe to call while holding a transaction.
type Progress func(frac float64)

type Func func(ctx context.Context, progress Progress) error

var ErrBusy = errors.New("a job with this key is already running")

type Manager struct {
	DB  *sql.DB
	Log *slog.Logger

	mu       sync.Mutex
	running  map[string]int64  // dedupe key -> job id
	progress map[int64]float64 // live progress of running jobs
	wg       sync.WaitGroup
	ctx      context.Context
	cancel   context.CancelFunc
}

// NewManager marks jobs left running by a previous process as failed.
func NewManager(db *sql.DB, log *slog.Logger) (*Manager, error) {
	if _, err := db.Exec(`UPDATE jobs SET status='failed', error='interrupted by restart'
		WHERE status IN ('queued','running')`); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{DB: db, Log: log, running: map[string]int64{}, progress: map[int64]float64{}, ctx: ctx, cancel: cancel}, nil
}

// Start launches fn in the background. key prevents two concurrent jobs on the
// same target (e.g. "scan:root:3"); ErrBusy returns the existing job's id.
func (m *Manager) Start(owner int64, typ, key string, fn Func) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.running[key]; ok {
		return id, ErrBusy
	}
	res, err := m.DB.Exec(`INSERT INTO jobs(owner_id, type, status, created_at) VALUES (?,?,?,?)`,
		owner, typ, Running, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	m.running[key] = id
	m.wg.Add(1)
	go m.run(id, key, fn)
	return id, nil
}

func (m *Manager) run(id int64, key string, fn Func) {
	defer m.wg.Done()
	defer func() {
		m.mu.Lock()
		delete(m.running, key)
		delete(m.progress, id)
		m.mu.Unlock()
	}()

	progress := func(f float64) {
		m.mu.Lock()
		m.progress[id] = f
		m.mu.Unlock()
	}

	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		return fn(m.ctx, progress)
	}()
	if err != nil {
		m.Log.Error("job failed", "id", id, "key", key, "err", err)
		m.DB.Exec(`UPDATE jobs SET status=?, error=? WHERE id=?`, Failed, err.Error(), id)
		return
	}
	m.DB.Exec(`UPDATE jobs SET status=?, progress=1 WHERE id=?`, Done, id)
}

// Get returns a job visible to owner.
func (m *Manager) Get(owner, id int64) (Job, error) {
	var j Job
	var e sql.NullString
	err := m.DB.QueryRow(`SELECT id, owner_id, type, status, progress, error, created_at FROM jobs
		WHERE id=? AND owner_id=?`, id, owner).Scan(&j.ID, &j.OwnerID, &j.Type, &j.Status, &j.Progress, &e, &j.Created)
	j.Error = e.String
	if err == nil && j.Status == Running {
		m.mu.Lock()
		j.Progress = m.progress[id]
		m.mu.Unlock()
	}
	return j, err
}

// Close cancels running jobs and waits for them to exit.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
}

// Wait blocks until all currently running jobs finish (used by tests).
func (m *Manager) Wait() { m.wg.Wait() }
