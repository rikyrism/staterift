package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/drift"
)

const (
	StatusRunning = "running"
	StatusError   = "error"
)

var ErrNotFound = errors.New("not found")

type Run struct {
	ID         int64      `json:"id"`
	Stack      string     `json:"stack"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	Findings   int        `json:"findings"`
}

type Finding struct {
	drift.Finding
	Attribution *attribution.Attribution `json:"attribution,omitempty"`
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	stack TEXT NOT NULL,
	trigger TEXT NOT NULL,
	status TEXT NOT NULL,
	started_at INTEGER NOT NULL,
	finished_at INTEGER,
	error TEXT NOT NULL DEFAULT '',
	findings INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS runs_stack ON runs (stack, id DESC);
CREATE TABLE IF NOT EXISTS findings (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id INTEGER NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
	address TEXT NOT NULL,
	type TEXT NOT NULL,
	kind TEXT NOT NULL,
	changes TEXT NOT NULL,
	ids TEXT NOT NULL,
	attribution TEXT
);
CREATE INDEX IF NOT EXISTS findings_run ON findings (run_id);
CREATE TABLE IF NOT EXISTS notified (
	stack TEXT PRIMARY KEY,
	fingerprint TEXT NOT NULL
);
`

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) CreateRun(ctx context.Context, stack, trigger string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO runs (stack, trigger, status, started_at) VALUES (?, ?, ?, ?)`,
		stack, trigger, StatusRunning, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) FinishRun(ctx context.Context, id int64, status, errMsg string, findings []Finding) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status = ?, finished_at = ?, error = ?, findings = ? WHERE id = ?`,
		status, time.Now().UnixMilli(), errMsg, len(findings), id); err != nil {
		return err
	}
	for _, f := range findings {
		changes, _ := json.Marshal(f.Changes)
		ids, _ := json.Marshal(f.IDs)
		var attr any
		if f.Attribution != nil {
			raw, _ := json.Marshal(f.Attribution)
			attr = string(raw)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO findings (run_id, address, type, kind, changes, ids, attribution) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, f.Address, f.Type, f.Kind, string(changes), string(ids), attr); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) InterruptRunning(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ?, finished_at = ?, error = 'interrupted' WHERE status = ?`,
		StatusError, time.Now().UnixMilli(), StatusRunning)
	return err
}

const runCols = `id, stack, trigger, status, started_at, finished_at, error, findings`

func scanRun(row interface{ Scan(...any) error }) (*Run, error) {
	var r Run
	var started int64
	var finished sql.NullInt64
	if err := row.Scan(&r.ID, &r.Stack, &r.Trigger, &r.Status, &started, &finished, &r.Error, &r.Findings); err != nil {
		return nil, err
	}
	r.StartedAt = time.UnixMilli(started).UTC()
	if finished.Valid {
		t := time.UnixMilli(finished.Int64).UTC()
		r.FinishedAt = &t
	}
	return &r, nil
}

func (s *Store) Run(ctx context.Context, id int64) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) Runs(ctx context.Context, stack string, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runCols+` FROM runs WHERE stack = ? ORDER BY id DESC LIMIT ?`, stack, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) LastFinished(ctx context.Context, stack string) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE stack = ? AND status != ? ORDER BY id DESC LIMIT 1`, stack, StatusRunning))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *Store) LastWithStatus(ctx context.Context, stack, status string) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE stack = ? AND status = ? ORDER BY id DESC LIMIT 1`, stack, status))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *Store) Findings(ctx context.Context, runID int64) ([]Finding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT address, type, kind, changes, ids, attribution FROM findings WHERE run_id = ? ORDER BY address`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Finding
	for rows.Next() {
		var f Finding
		var changes, ids string
		var attr sql.NullString
		if err := rows.Scan(&f.Address, &f.Type, &f.Kind, &changes, &ids, &attr); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(changes), &f.Changes); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &f.IDs); err != nil {
			return nil, err
		}
		if attr.Valid {
			f.Attribution = &attribution.Attribution{}
			if err := json.Unmarshal([]byte(attr.String), f.Attribution); err != nil {
				return nil, err
			}
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) Prune(ctx context.Context, keep int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id IN (
		SELECT id FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY stack ORDER BY id DESC) AS n FROM runs) WHERE n > ?)`, keep)
	return err
}

func (s *Store) LastSettled(ctx context.Context, stack string, before int64) (*Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE stack = ? AND id < ? AND status IN ('clean', 'drifted') ORDER BY id DESC LIMIT 1`, stack, before))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (s *Store) Notified(ctx context.Context, stack string) (string, error) {
	var fp string
	err := s.db.QueryRowContext(ctx, `SELECT fingerprint FROM notified WHERE stack = ?`, stack).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return fp, err
}

func (s *Store) SetNotified(ctx context.Context, stack, fingerprint string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notified (stack, fingerprint) VALUES (?, ?)
		ON CONFLICT (stack) DO UPDATE SET fingerprint = excluded.fingerprint`, stack, fingerprint)
	return err
}
