package jobs

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"time"
)

// Daily enqueues a job kind once per day at hour:minute server time.
type Daily struct {
	Kind         string
	Hour, Minute int
	// At, if set, replaces Hour and Minute with a time that can change.
	At func(ctx context.Context) (hour, minute int, err error)
}

// Schedule checks the plan every minute until ctx is cancelled.
func (q *Queue) Schedule(ctx context.Context, plan []Daily) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		for _, d := range plan {
			if err := q.due(ctx, d); err != nil && ctx.Err() == nil {
				log.Printf("scheduler %s: %v", d.Kind, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// due enqueues the job if its latest planned time has not been handled yet.
// A run missed while the panel was down is caught up once.
func (q *Queue) due(ctx context.Context, d Daily) error {
	now := q.Now()
	if d.At != nil {
		var err error
		if d.Hour, d.Minute, err = d.At(ctx); err != nil {
			return err
		}
	}
	slot := time.Date(now.Year(), now.Month(), now.Day(), d.Hour, d.Minute, 0, 0, now.Location())
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	key := "schedule." + d.Kind
	var last string
	err := q.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if n, _ := strconv.ParseInt(last, 10, 64); n >= slot.Unix() {
		return nil
	}
	pending, err := q.Pending(ctx, d.Kind)
	if err != nil {
		return err
	}
	if !pending {
		if _, err := q.Enqueue(ctx, d.Kind, nil); err != nil {
			return err
		}
	}
	_, err = q.db.ExecContext(ctx,
		"INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
		key, strconv.FormatInt(slot.Unix(), 10))
	return err
}
