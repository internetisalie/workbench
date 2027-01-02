package notebooks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/internetisalie/workbench/demo/notes"
)

// One row is one request that was carried out: the text of a note from a position of its
// notebook on, and the record that answers the same request again. Rows are only added.
const (
	createEntries = `CREATE TABLE IF NOT EXISTS notes_entries (
		notebook     TEXT    NOT NULL,
		position     INTEGER NOT NULL,
		number       TEXT    NOT NULL,
		requested_id TEXT    NOT NULL,
		note_id      TEXT    NOT NULL,
		text         TEXT    NOT NULL,
		PRIMARY KEY (notebook, position),
		UNIQUE (notebook, number)
	) STRICT`
	indexEntries = `CREATE INDEX IF NOT EXISTS notes_entries_note ON notes_entries (notebook, note_id, position)`
)

// scope is one notebook inside a transaction.
type scope struct {
	tx       *sql.Tx
	notebook string
}

type entry struct {
	position    notes.Position
	number      string
	requestedID string // empty for an added note
	note        notes.Note
}

func createTable(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{createEntries, indexEntries} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create the notes table: %w", err)
		}
	}
	return nil
}

// recorded returns what the request with this number led to, if it was carried out.
func recorded(ctx context.Context, s scope, number string) (entry, bool, error) {
	var e entry
	err := s.tx.QueryRowContext(ctx,
		`SELECT requested_id, note_id, text FROM notes_entries WHERE notebook = ? AND number = ?`,
		s.notebook, number).Scan(&e.requestedID, &e.note.ID, &e.note.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return entry{}, false, nil
	}
	if err != nil {
		return entry{}, false, fmt.Errorf("read the record of a request: %w", err)
	}
	return e, true, nil
}

func countNotes(ctx context.Context, s scope) (count int, err error) {
	err = s.tx.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT note_id) FROM notes_entries WHERE notebook = ?`, s.notebook).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count the notes: %w", err)
	}
	return count, nil
}

func hasNote(ctx context.Context, s scope, id string) (has bool, err error) {
	err = s.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM notes_entries WHERE notebook = ? AND note_id = ?)`,
		s.notebook, id).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("look for a note: %w", err)
	}
	return has, nil
}

func lastPosition(ctx context.Context, s scope) (last notes.Position, err error) {
	err = s.tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(position), 0) FROM notes_entries WHERE notebook = ?`, s.notebook).Scan(&last)
	if err != nil {
		return 0, fmt.Errorf("read the last position: %w", err)
	}
	return last, nil
}

func insert(ctx context.Context, s scope, e entry) error {
	_, err := s.tx.ExecContext(ctx,
		`INSERT INTO notes_entries (notebook, position, number, requested_id, note_id, text) VALUES (?, ?, ?, ?, ?, ?)`,
		s.notebook, e.position, e.number, e.requestedID, e.note.ID, e.note.Text)
	if err != nil {
		return fmt.Errorf("store a note: %w", err)
	}
	return nil
}

// latestNotes returns each note with its latest text, in the order the notes were added.
func latestNotes(ctx context.Context, s scope) ([]notes.Note, error) {
	rows, err := s.tx.QueryContext(ctx,
		`SELECT latest.note_id, latest.text
		FROM (SELECT note_id, MIN(position) AS first, MAX(position) AS last
			FROM notes_entries WHERE notebook = ? GROUP BY note_id) AS added
		JOIN notes_entries AS latest ON latest.notebook = ? AND latest.position = added.last
		ORDER BY added.first`,
		s.notebook, s.notebook)
	if err != nil {
		return nil, fmt.Errorf("read the notes: %w", err)
	}
	return collect(rows, func(n *notes.Note) error { return rows.Scan(&n.ID, &n.Text) })
}

func changesAfter(ctx context.Context, s scope, after notes.Position) ([]notes.Change, error) {
	rows, err := s.tx.QueryContext(ctx,
		`SELECT position, note_id, text FROM notes_entries WHERE notebook = ? AND position > ? ORDER BY position`,
		s.notebook, after)
	if err != nil {
		return nil, fmt.Errorf("read the changes: %w", err)
	}
	return collect(rows, func(c *notes.Change) error { return rows.Scan(&c.At, &c.Note.ID, &c.Note.Text) })
}

// collect reads every row and closes rows. A failure gives no part of them.
func collect[T any](rows *sql.Rows, scan func(*T) error) ([]T, error) {
	defer func() { _ = rows.Close() }()
	var all []T
	for rows.Next() {
		var one T
		if err := scan(&one); err != nil {
			return nil, fmt.Errorf("read a row: %w", err)
		}
		all = append(all, one)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows: %w", err)
	}
	return all, nil
}
