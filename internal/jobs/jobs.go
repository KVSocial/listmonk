// Package jobs is a small background job queue stored in Postgres (the
// kvs_jobs table). Features register a handler for a job type and enqueue
// jobs; a worker loop claims due jobs with FOR UPDATE SKIP LOCKED, so several
// listmonk instances can share the queue without running a job twice.
//
// A failed job is retried with a growing delay until it reaches its maximum
// attempts. A job whose worker died (left "running" past StaleAfter) is
// claimed again.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
	null "gopkg.in/volatiletech/null.v6"
)

// Job statuses.
const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// Job is a row of the kvs_jobs table.
type Job struct {
	ID          int64           `db:"id"`
	Type        string          `db:"type"`
	RefID       null.Int64      `db:"ref_id"`
	Payload     json.RawMessage `db:"payload"`
	Status      string          `db:"status"`
	Attempts    int             `db:"attempts"`
	MaxAttempts int             `db:"max_attempts"`
	Error       string          `db:"error"`
	RunAfter    time.Time       `db:"run_after"`
	StartedAt   null.Time       `db:"started_at"`
	FinishedAt  null.Time       `db:"finished_at"`
	CreatedAt   time.Time       `db:"created_at"`
	UpdatedAt   time.Time       `db:"updated_at"`
}

// LastAttempt reports whether a failure now would fail the job for good.
func (j Job) LastAttempt() bool {
	return j.Attempts >= j.MaxAttempts
}

// Handler runs jobs of one type.
type Handler struct {
	// Run does the work. Return Permanent(err) for an error that retrying
	// cannot fix.
	Run func(ctx context.Context, j Job) error

	// OnRetry, optional, is called when a failed job will be tried again.
	OnRetry func(j Job, err error)

	// OnFail, optional, is called once when a job has failed for good.
	OnFail func(j Job, err error)

	// Timeout limits one run. It must be shorter than the queue's StaleAfter.
	Timeout time.Duration

	// MaxAttempts for jobs enqueued without one. Defaults to 3.
	MaxAttempts int
}

type permanentErr struct{ err error }

func (e permanentErr) Error() string { return e.err.Error() }
func (e permanentErr) Unwrap() error { return e.err }

// Permanent marks an error as one that retrying cannot fix.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentErr{err}
}

// Opt configures a Queue.
type Opt struct {
	// PollInterval is how often the queue looks for due jobs.
	PollInterval time.Duration

	// StaleAfter is how long a running job may go before it is considered
	// abandoned and claimed again.
	StaleAfter time.Duration

	// Workers is the number of jobs run at once.
	Workers int

	// Retention is how long finished jobs are kept.
	Retention time.Duration
}

// Queue runs registered jobs.
type Queue struct {
	q   *models.Queries
	opt Opt
	log *log.Logger

	mu       sync.RWMutex
	handlers map[string]Handler

	wake chan struct{}
	done chan struct{} // closed when Run returns
}

// New returns a queue. Call Run to start processing.
func New(q *models.Queries, opt Opt, lo *log.Logger) *Queue {
	if opt.PollInterval <= 0 {
		opt.PollInterval = 5 * time.Second
	}
	if opt.StaleAfter <= 0 {
		opt.StaleAfter = 15 * time.Minute
	}
	if opt.Workers <= 0 {
		opt.Workers = 1
	}
	if opt.Retention <= 0 {
		opt.Retention = 30 * 24 * time.Hour
	}

	return &Queue{q: q, opt: opt, log: lo, handlers: map[string]Handler{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// Register sets the handler of a job type. Register handlers before Run.
func (q *Queue) Register(typ string, h Handler) {
	if h.MaxAttempts <= 0 {
		h.MaxAttempts = 3
	}
	if h.Timeout <= 0 || h.Timeout >= q.opt.StaleAfter {
		h.Timeout = q.opt.StaleAfter - time.Minute
	}

	q.mu.Lock()
	q.handlers[typ] = h
	q.mu.Unlock()
}

// Enqueue adds a job of a registered type for a reference (such as a
// campaign ID). It returns false, without an error, when that type and
// reference already has an unfinished job.
func (q *Queue) Enqueue(typ string, refID int64, payload any) (bool, error) {
	q.mu.RLock()
	h, ok := q.handlers[typ]
	q.mu.RUnlock()
	if !ok {
		return false, fmt.Errorf("unknown job type %q", typ)
	}

	if payload == nil {
		payload = map[string]any{}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}

	var id int64
	if err := q.q.EnqueueJob.Get(&id, typ, refID, b, h.MaxAttempts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}

	// Wake a worker without waiting for the next poll.
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true, nil
}

// Run processes jobs until ctx is cancelled.
func (q *Queue) Run(ctx context.Context) {
	defer close(q.done)

	var wg sync.WaitGroup
	for i := 0; i < q.opt.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.work(ctx)
		}()
	}

	// Clear out old finished jobs now and then.
	cleanup := time.NewTicker(6 * time.Hour)
	defer cleanup.Stop()
	q.cleanup()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-cleanup.C:
			q.cleanup()
		}
	}
}

func (q *Queue) work(ctx context.Context) {
	t := time.NewTicker(q.opt.PollInterval)
	defer t.Stop()

	for {
		// Run due jobs back to back, then wait.
		for ctx.Err() == nil && q.runNext(ctx) {
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-q.wake:
		}
	}
}

// runNext claims and runs one due job. It returns false when there was none.
func (q *Queue) runNext(ctx context.Context) bool {
	q.mu.RLock()
	types := make([]string, 0, len(q.handlers))
	for t := range q.handlers {
		types = append(types, t)
	}
	q.mu.RUnlock()
	if len(types) == 0 {
		return false
	}

	var j Job
	if err := q.q.ClaimJob.Get(&j, pq.Array(types), interval(q.opt.StaleAfter)); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			q.log.Printf("error claiming a job: %v", err)
		}
		return false
	}

	q.mu.RLock()
	h := q.handlers[j.Type]
	q.mu.RUnlock()

	// A job reclaimed from a dead worker may have used up its attempts.
	if j.Attempts > j.MaxAttempts {
		q.fail(h, j, errors.New("the job was abandoned too many times"))
		return true
	}

	err := q.run(ctx, h, j)
	switch {
	case err == nil:
		if _, err := q.q.FinishJob.Exec(j.ID); err != nil {
			q.log.Printf("error finishing job %d: %v", j.ID, err)
		}

	case ctx.Err() != nil:
		// Shutting down: put the job back so the next start picks it up at once.
		q.log.Printf("job %d (%s) interrupted by shutdown, queued again", j.ID, j.Type)
		if _, e := q.q.ReleaseJob.Exec(j.ID); e != nil {
			q.log.Printf("error requeuing job %d: %v", j.ID, e)
		}

	case errors.As(err, new(permanentErr)) || j.LastAttempt():
		q.fail(h, j, err)

	default:
		delay := time.Duration(j.Attempts) * time.Minute
		q.log.Printf("job %d (%s) failed, retrying in %v: %v", j.ID, j.Type, delay, err)
		if _, e := q.q.RetryJob.Exec(j.ID, err.Error(), interval(delay)); e != nil {
			q.log.Printf("error rescheduling job %d: %v", j.ID, e)
		}
		if h.OnRetry != nil {
			h.OnRetry(j, err)
		}
	}
	return true
}

// Wait waits up to timeout for Run to return after its context is cancelled,
// so interrupted jobs are put back before the DB is closed. It reports whether
// Run returned in time.
func (q *Queue) Wait(timeout time.Duration) bool {
	select {
	case <-q.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// run runs a handler with its timeout, turning a panic into an error.
func (q *Queue) run(ctx context.Context, h Handler, j Job) (err error) {
	ctx, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()

	defer func() {
		if r := recover(); r != nil {
			err = Permanent(fmt.Errorf("job panicked: %v", r))
		}
	}()
	return h.Run(ctx, j)
}

func (q *Queue) fail(h Handler, j Job, err error) {
	q.log.Printf("job %d (%s) failed: %v", j.ID, j.Type, err)
	if _, e := q.q.FailJob.Exec(j.ID, err.Error()); e != nil {
		q.log.Printf("error failing job %d: %v", j.ID, e)
	}
	if h.OnFail != nil {
		h.OnFail(j, err)
	}
}

func (q *Queue) cleanup() {
	if _, err := q.q.DeleteOldJobs.Exec(interval(q.opt.Retention)); err != nil {
		q.log.Printf("error deleting old jobs: %v", err)
	}
}

// interval formats a duration as a Postgres interval.
func interval(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Second), 10) + " seconds"
}
