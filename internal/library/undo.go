package library

import (
	"context"
	"time"
)

// Undo reverts operation op. When later operations touch the same items
// it returns ErrLaterChanges unless withLater is set, in which case those
// are undone first, newest first.
func (f *Files) Undo(ctx context.Context, owner, op int64, withLater bool) (UndoResult, error) {
	res := UndoResult{Undone: []int64{}, Problems: []string{}}
	o, err := getOp(ctx, f.DB, owner, op)
	if err != nil {
		return res, err
	}
	if o.UndoneAt != nil {
		return res, ErrOpUndone
	}
	if o.Lost != "" {
		return res, &LostError{o.Lost}
	}
	later, err := LaterChanges(ctx, f.DB, owner, op)
	if err != nil {
		return res, err
	}
	if len(later) > 0 && !withLater {
		return res, ErrLaterChanges
	}
	for _, l := range later {
		if l.Lost != "" {
			return res, &LostError{"a later change can't be undone: " + l.Lost}
		}
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	trips := false
	for _, x := range append(later, o) {
		p, err := f.undoOne(ctx, owner, x)
		if err != nil {
			return res, err
		}
		res.Undone = append(res.Undone, x.ID)
		res.Problems = append(res.Problems, p...)
		trips = trips || x.Kind == OpDate || x.Kind == OpLocation || x.Kind == OpDelete || x.Kind == OpRestore || x.Kind == OpEdit || x.Kind == OpDedupe
	}
	if trips {
		RecomputeTrips(ctx, f.DB, owner, f.Trips)
	}
	f.Writer.Kick()
	return res, nil
}

// LostError: the change can no longer be undone.
type LostError struct{ Why string }

func (e *LostError) Error() string { return "this change can no longer be undone: " + e.Why }

func (f *Files) undoOne(ctx context.Context, owner int64, o Operation) ([]string, error) {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	items, err := opItems(ctx, tx, o.ID)
	if err != nil {
		return nil, err
	}
	var problems []string
	switch o.Kind {
	case OpMove, OpRename, OpDelete:
		problems = f.undoPlaces(ctx, tx, owner, items)
	case OpDedupe:
		problems = f.undoDedupe(ctx, tx, owner, items)
	case OpRestore, OpEdit:
		problems = f.retrash(ctx, tx, owner, items)
	default: // metadata
		problems = undoMeta(ctx, tx, owner, items)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operations SET undone_at=? WHERE id=?`, time.Now().Unix(), o.ID); err != nil {
		return nil, err
	}
	return problems, tx.Commit()
}
