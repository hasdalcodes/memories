package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// History: every file operation and metadata change is an operation with
// one row per item holding the state before and after, so it can be undone.

// Operation kinds.
const (
	OpMove     = "move"
	OpRename   = "rename"
	OpDelete   = "delete"
	OpRestore  = "restore"
	OpEdit     = "edit"
	OpDate     = "date"
	OpLocation = "location"
	OpText     = "text"
	OpTags     = "tags"
)

var (
	ErrOpNotFound   = errors.New("change not found")
	ErrOpUndone     = errors.New("this change was already undone")
	ErrLaterChanges = errors.New("later changes touch the same files")
)

// Operation is one entry of the history.
type Operation struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	CreatedAt int64  `json:"created_at"`
	UndoneAt  *int64 `json:"undone_at"`
	Lost      string `json:"lost,omitempty"` // why it can't be undone any more
	Items     int    `json:"items"`
	Undoable  bool   `json:"undoable"`
}

// opWriter records one operation inside a transaction.
type opWriter struct {
	tx *sql.Tx
	id int64
	n  int
}

func newOp(ctx context.Context, tx *sql.Tx, owner int64, kind, summary string) (*opWriter, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO operations(owner_id, kind, summary, created_at) VALUES (?,?,?,?)`,
		owner, kind, summary, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &opWriter{tx: tx, id: id}, nil
}

func (o *opWriter) add(ctx context.Context, media int64, before, after any) error {
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	o.n++
	_, err = o.tx.ExecContext(ctx, `INSERT OR REPLACE INTO operation_items(op_id, media_id, before, after) VALUES (?,?,?,?)`,
		o.id, media, string(b), string(a))
	return err
}

// finish drops an operation that ended up with no items.
func (o *opWriter) finish(ctx context.Context) (int64, error) {
	if o.n == 0 {
		_, err := o.tx.ExecContext(ctx, `DELETE FROM operations WHERE id=?`, o.id)
		return 0, err
	}
	return o.id, nil
}

// History lists owner's operations, newest first, before the given id (0 = all).
func History(ctx context.Context, db *sql.DB, owner, before int64, limit int) ([]Operation, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT o.id, o.kind, o.summary, o.created_at, o.undone_at, COALESCE(o.lost, ''),
		(SELECT count(*) FROM operation_items i WHERE i.op_id = o.id)
		FROM operations o WHERE o.owner_id = ?`
	args := []any{owner}
	if before > 0 {
		q += ` AND o.id < ?`
		args = append(args, before)
	}
	rows, err := db.QueryContext(ctx, q+` ORDER BY o.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operation{}
	for rows.Next() {
		var o Operation
		if err := rows.Scan(&o.ID, &o.Kind, &o.Summary, &o.CreatedAt, &o.UndoneAt, &o.Lost, &o.Items); err != nil {
			return nil, err
		}
		o.Undoable = o.UndoneAt == nil && o.Lost == ""
		out = append(out, o)
	}
	return out, rows.Err()
}

func getOp(ctx context.Context, q queryer, owner, id int64) (Operation, error) {
	var o Operation
	err := q.QueryRowContext(ctx, `SELECT o.id, o.kind, o.summary, o.created_at, o.undone_at, COALESCE(o.lost, ''),
		(SELECT count(*) FROM operation_items i WHERE i.op_id = o.id)
		FROM operations o WHERE o.id = ? AND o.owner_id = ?`, id, owner).
		Scan(&o.ID, &o.Kind, &o.Summary, &o.CreatedAt, &o.UndoneAt, &o.Lost, &o.Items)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrOpNotFound
	}
	o.Undoable = o.UndoneAt == nil && o.Lost == ""
	return o, err
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// LaterChanges returns the not-undone operations after op that touch any of
// its items, newest first.
func LaterChanges(ctx context.Context, db *sql.DB, owner, op int64) ([]Operation, error) {
	if _, err := getOp(ctx, db, owner, op); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT o.id FROM operations o
		JOIN operation_items i ON i.op_id = o.id
		WHERE o.owner_id = ? AND o.id > ? AND o.undone_at IS NULL
		  AND i.media_id IN (SELECT media_id FROM operation_items WHERE op_id = ?)
		ORDER BY o.id DESC`, owner, op, op)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := []Operation{}
	for _, id := range ids {
		o, err := getOp(ctx, db, owner, id)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

type opItem struct {
	media         int64
	before, after json.RawMessage
}

func opItems(ctx context.Context, q queryer, op int64) ([]opItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT media_id, before, after FROM operation_items WHERE op_id = ? ORDER BY media_id`, op)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []opItem
	for rows.Next() {
		var it opItem
		var b, a string
		if err := rows.Scan(&it.media, &b, &a); err != nil {
			return nil, err
		}
		it.before, it.after = json.RawMessage(b), json.RawMessage(a)
		out = append(out, it)
	}
	return out, rows.Err()
}

// UndoResult reports what an undo did.
type UndoResult struct {
	Undone   []int64  `json:"undone"`   // operation ids, in the order undone
	Problems []string `json:"problems"` // items that could not be put back
}

// markLost flags operations that need the given (now deleted) media.
func markLost(ctx context.Context, tx *sql.Tx, ids []int64, why string) error {
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{why}
		for _, id := range chunk {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operations SET lost = ? WHERE undone_at IS NULL AND lost IS NULL AND id IN
			(SELECT op_id FROM operation_items WHERE media_id IN (?`+strings.Repeat(",?", len(chunk)-1)+`))`, args...); err != nil {
			return err
		}
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
