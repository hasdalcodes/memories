package jobs

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"memories/internal/db"
)

// A job reporting progress while it holds a write transaction must not
// deadlock (the in-memory test DB has a single connection; on disk, the
// progress write would wait for the scan's write lock).
func TestProgressWhileHoldingTransaction(t *testing.T) {
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Exec(`INSERT INTO users(id, email, pw_hash, created_at) VALUES (1, 'a@x', 'x', 0)`)
	m, err := NewManager(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	seen := make(chan float64, 1)
	id, err := m.Start(1, "test", "k", func(ctx context.Context, progress Progress) error {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for i := 1; i <= 6; i++ {
			progress(float64(i) / 10)
			time.Sleep(120 * time.Millisecond)
		}
		if _, err := tx.Exec(`INSERT INTO users(email, pw_hash, created_at) VALUES ('b@x', 'x', 0)`); err != nil {
			return err
		}
		// Progress is readable from memory while the job still runs.
		select {
		case f := <-seen:
			_ = f
		default:
		}
		return tx.Commit()
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { m.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("job deadlocked")
	}
	j, err := m.Get(1, id)
	if err != nil || j.Status != Done || j.Progress != 1 {
		t.Fatalf("job %+v %v", j, err)
	}
	if _, err := m.Get(2, id); err == nil {
		t.Fatal("other owner can read the job")
	}
}

func TestLiveProgress(t *testing.T) {
	d, _ := db.Open(":memory:")
	defer d.Close()
	d.Exec(`INSERT INTO users(id, email, pw_hash, created_at) VALUES (1, 'a@x', 'x', 0)`)
	m, _ := NewManager(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()
	release := make(chan struct{})
	id, _ := m.Start(1, "test", "k", func(ctx context.Context, progress Progress) error {
		progress(0.42)
		<-release
		return nil
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		j, _ := m.Get(1, id)
		if j.Status == Running && j.Progress == 0.42 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live progress not visible: %+v", j)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := m.Start(1, "test", "k", nil); err != ErrBusy {
		t.Fatalf("dedupe: %v", err)
	}
	close(release)
	m.Wait()
}
