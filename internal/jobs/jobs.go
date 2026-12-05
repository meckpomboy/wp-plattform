// Package jobs runs long actions one after another and records their log.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"

	"github.com/meckpomboy/wp-plattform/internal/store"
)

// Job states.
const (
	Queued  = "queued"
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

const (
	maxLine = 2000
	maxLog  = 256 << 10
)

// ErrNotFound is returned for unknown job ids.
var ErrNotFound = errors.New("job not found")

// Job is one entry of the queue.
type Job struct {
	ID       int64
	Kind     string
	Title    string
	Params   []byte
	Status   string
	Log      string
	Created  time.Time
	Finished time.Time // zero while not finished
}

// Func does the work of one job kind. Errors and log lines must never contain secrets.
type Func func(ctx context.Context, r *Run) error

type kind struct {
	title string
	fn    Func
}

// Queue is the job queue with its single worker.
type Queue struct {
	db    *sql.DB
	kinds map[string]kind
	wake  chan struct{}
	Now   func() time.Time
}

// New returns an empty queue. Register all kinds before calling Work.
func New(s *store.Store) *Queue {
	return &Queue{db: s.DB, kinds: map[string]kind{}, wake: make(chan struct{}, 1), Now: time.Now}
}

// Register adds a job kind with its German title.
func (q *Queue) Register(name, title string, fn Func) {
	q.kinds[name] = kind{title, fn}
}

// Enqueue stores a new job. params must not contain plain text secrets.
func (q *Queue) Enqueue(ctx context.Context, name string, params any) (int64, error) {
	if _, ok := q.kinds[name]; !ok {
		return 0, fmt.Errorf("unknown job kind %q", name)
	}
	raw := []byte("{}")
	if params != nil {
		var err error
		if raw, err = json.Marshal(params); err != nil {
			return 0, err
		}
	}
	res, err := q.db.ExecContext(ctx, "INSERT INTO jobs (kind, params_json, status, created_at) VALUES (?, ?, ?, ?)",
		name, string(raw), Queued, q.Now().Unix())
	if err != nil {
		return 0, err
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return res.LastInsertId()
}

// Pending reports whether a job of this kind is queued or running.
func (q *Queue) Pending(ctx context.Context, name string) (bool, error) {
	var n int
	err := q.db.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE kind = ? AND status IN (?, ?)",
		name, Queued, Running).Scan(&n)
	return n > 0, err
}

const columns = "id, kind, params_json, status, log, created_at, finished_at"

func (q *Queue) scan(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var params string
	var created int64
	var finished sql.NullInt64
	if err := row.Scan(&j.ID, &j.Kind, &params, &j.Status, &j.Log, &created, &finished); err != nil {
		return Job{}, err
	}
	j.Params, j.Created = []byte(params), time.Unix(created, 0)
	if finished.Valid {
		j.Finished = time.Unix(finished.Int64, 0)
	}
	j.Title = j.Kind
	if k, ok := q.kinds[j.Kind]; ok {
		j.Title = k.title
	}
	return j, nil
}

// Get returns one job with its log.
func (q *Queue) Get(ctx context.Context, id int64) (Job, error) {
	j, err := q.scan(q.db.QueryRowContext(ctx, "SELECT "+columns+" FROM jobs WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}

// List returns the newest jobs first.
func (q *Queue) List(ctx context.Context, limit int) ([]Job, error) {
	rows, err := q.db.QueryContext(ctx, "SELECT "+columns+" FROM jobs ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Job
	for rows.Next() {
		j, err := q.scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, j)
	}
	return list, rows.Err()
}

// Ahead returns how many jobs will run before the queued job id.
func (q *Queue) Ahead(ctx context.Context, id int64) (int, error) {
	var n int
	err := q.db.QueryRowContext(ctx, "SELECT count(*) FROM jobs WHERE status = ? OR (status = ? AND id < ?)",
		Running, Queued, id).Scan(&n)
	return n, err
}

// Recover marks jobs that were running when the panel stopped as failed.
func (q *Queue) Recover(ctx context.Context) error {
	_, err := q.db.ExecContext(ctx,
		"UPDATE jobs SET status = ?, finished_at = ?, log = log || ? WHERE status = ?",
		Failed, q.Now().Unix(), "✗ Fehler: Das Panel wurde während der Aufgabe beendet.\n", Running)
	return err
}

// Work processes queued jobs until ctx is cancelled. Run it in exactly one goroutine.
func (q *Queue) Work(ctx context.Context) {
	for ctx.Err() == nil {
		ran, err := q.next(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("job queue: %v", err)
		}
		if ran {
			continue
		}
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-time.After(5 * time.Second): // retry after database errors
		}
	}
}

// next runs the oldest queued job, if there is one.
func (q *Queue) next(ctx context.Context) (bool, error) {
	j, err := q.scan(q.db.QueryRowContext(ctx,
		"UPDATE jobs SET status = ?, started_at = ? WHERE id = (SELECT min(id) FROM jobs WHERE status = ?) RETURNING "+columns,
		Running, q.Now().Unix(), Queued))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The result must be written even if the panel is shutting down.
	write := context.WithoutCancel(ctx)
	r := &Run{q: q, ctx: write, Job: j}
	status := Done
	if err := q.call(ctx, r); err != nil {
		status = Failed
		r.write("✗ Fehler: " + clean(err.Error()))
	}
	_, err = q.db.ExecContext(write, "UPDATE jobs SET status = ?, finished_at = ? WHERE id = ?",
		status, q.Now().Unix(), j.ID)
	return true, err
}

func (q *Queue) call(ctx context.Context, r *Run) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("job %d panicked: %v", r.Job.ID, p)
			err = errors.New("interner Fehler, Details im Server-Protokoll")
		}
	}()
	k, ok := q.kinds[r.Job.Kind]
	if !ok {
		return fmt.Errorf("unbekannte Aufgabenart %q", r.Job.Kind)
	}
	return k.fn(ctx, r)
}

// Run is the handle of the running job.
type Run struct {
	q   *Queue
	ctx context.Context
	Job Job
}

// Step runs one step with its own timeout and logs the outcome. fn must honour the context.
func (r *Run) Step(ctx context.Context, name string, timeout time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := ctx.Err()
	if err == nil {
		err = fn(ctx)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	r.write("✓ " + clean(name))
	return nil
}

// Note adds a free text line, for example about a rollback.
func (r *Run) Note(text string) { r.write("· " + clean(text)) }

// Rollback marks the point from which a job undoes its steps.
func (r *Run) Rollback(text string) { r.write("↺ " + clean(text)) }

func (r *Run) write(line string) {
	if _, err := r.q.db.ExecContext(r.ctx, "UPDATE jobs SET log = log || ? WHERE id = ? AND length(log) < ?",
		line+"\n", r.Job.ID, maxLog); err != nil {
		log.Printf("job %d log: %v", r.Job.ID, err)
	}
}

// clean removes control and format characters, because output of containers is untrusted.
func clean(s string) string {
	s = strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' {
			return ' '
		}
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	if len(s) > maxLine {
		s = strings.ToValidUTF8(s[:maxLine], "") + " …"
	}
	return s
}
