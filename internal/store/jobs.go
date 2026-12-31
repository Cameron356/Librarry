package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Job mirrors the jobs table. Trigger is the API-facing name of trigger_src.
type Job struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	SeriesID     *int64  `json:"series_id"`
	BookID       *int64  `json:"book_id"`
	Args         string  `json:"-"`
	Status       string  `json:"status"`
	Priority     int     `json:"priority"`
	Attempts     int     `json:"attempts"`
	MaxAttempts  int     `json:"max_attempts"`
	ScheduledFor string  `json:"scheduled_for"`
	StartedAt    *string `json:"started_at"`
	FinishedAt   *string `json:"finished_at"`
	DurationMs   *int64  `json:"duration_ms"`
	TriggerSrc   string  `json:"trigger"`
	Message      string  `json:"message"`
	Result       string  `json:"-"`
	Log          string  `json:"log,omitempty"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

// JobInput is the enqueue request.
type JobInput struct {
	Name         string
	SeriesID     *int64
	BookID       *int64
	Args         string
	Priority     int
	MaxAttempts  int
	ScheduledFor string
	TriggerSrc   string
}

// DefaultMaxAttempts returns the spec default for a job type.
func DefaultMaxAttempts(name string) int {
	switch name {
	case "RefreshSeries":
		return 2
	case "SearchMissing", "SearchSeries", "RSSSync", "ImportScan", "QueueSync", "NewReleases",
		"LoanSync", "ReturnDueLoans", "HoldSync":
		return 3
	case "Backup", "HealthCheck":
		return 1
	}
	return 1
}

// ValidJobName reports whether name is one of the job types.
func ValidJobName(name string) bool {
	switch name {
	case "RefreshSeries", "SearchMissing", "SearchSeries", "RSSSync", "ImportScan", "Backup", "HealthCheck", "QueueSync", "NewReleases",
		"LoanSync", "ReturnDueLoans", "HoldSync":
		return true
	}
	return false
}

const jobSelect = `SELECT id, name, series_id, book_id, args, status, priority, attempts, max_attempts,
 scheduled_for, started_at, finished_at, duration_ms, trigger_src, message, result, log,
 created_at, updated_at FROM jobs`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var sid, bid, dur sql.NullInt64
	var started, finished sql.NullString
	if err := row.Scan(&j.ID, &j.Name, &sid, &bid, &j.Args, &j.Status, &j.Priority, &j.Attempts,
		&j.MaxAttempts, &j.ScheduledFor, &started, &finished, &dur, &j.TriggerSrc, &j.Message,
		&j.Result, &j.Log, &j.CreatedAt, &j.UpdatedAt); err != nil {
		return nil, err
	}
	j.SeriesID, j.BookID = nip(sid), nip(bid)
	j.StartedAt, j.FinishedAt = nsp(started), nsp(finished)
	j.DurationMs = nip(dur)
	return &j, nil
}

// EnqueueJob inserts a queued job. If an active job of the same name already
// exists it returns that job with deduped=true.
func (d *DB) EnqueueJob(ctx context.Context, in JobInput) (*Job, bool, error) {
	if in.TriggerSrc == "" {
		in.TriggerSrc = "manual"
	}
	if in.Args == "" {
		in.Args = "{}"
	}
	if in.MaxAttempts <= 0 {
		in.MaxAttempts = DefaultMaxAttempts(in.Name)
	}
	sched := in.ScheduledFor
	if sched == "" {
		sched = Now()
	}
	now := Now()
	// Check active first for a clean dedupe answer.
	if existing, err := d.ActiveJobByName(ctx, in.Name); err == nil && existing != nil {
		return existing, true, nil
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO jobs(name, series_id, book_id, args, status, priority, attempts, max_attempts,
		 scheduled_for, trigger_src, message, result, log, created_at, updated_at)
		 VALUES(?,?,?,?,'queued',?,0,?,?,?,'','{}','',?,?)
		 ON CONFLICT DO NOTHING`,
		in.Name, npAny(in.SeriesID), npAny(in.BookID), in.Args, in.Priority, in.MaxAttempts,
		sched, in.TriggerSrc, now, now)
	if err != nil {
		return nil, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		existing, aerr := d.ActiveJobByName(ctx, in.Name)
		if aerr == nil && existing != nil {
			return existing, true, nil
		}
		return nil, false, errors.New("job enqueue conflict")
	}
	id, _ := res.LastInsertId()
	j, err := d.GetJob(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return j, false, nil
}

// ActiveJobByName returns the queued/running job with name, or nil.
func (d *DB) ActiveJobByName(ctx context.Context, name string) (*Job, error) {
	j, err := scanJob(d.QueryRowContext(ctx,
		jobSelect+" WHERE name = ? AND status IN ('queued','running') ORDER BY id DESC LIMIT 1", name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

// GetJob fetches a job row.
func (d *DB) GetJob(ctx context.Context, id int64) (*Job, error) {
	j, err := scanJob(d.QueryRowContext(ctx, jobSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return j, err
}

// JobFilter filters ListJobs.
type JobFilter struct {
	Name   string
	Status string
	Limit  int
	Offset int
}

// ListJobs returns jobs newest first plus total.
func (d *DB) ListJobs(ctx context.Context, f JobFilter) ([]Job, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Name != "" {
		where = append(where, "name = ?")
		args = append(args, f.Name)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		jobSelect+" WHERE "+whereSQL+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *j)
	}
	return out, total, rows.Err()
}

// ClaimJob atomically claims the next due queued job.
func (d *DB) ClaimJob(ctx context.Context) (*Job, error) {
	now := Now()
	row := d.QueryRowContext(ctx,
		`UPDATE jobs SET status='running', started_at=?, attempts=attempts+1, updated_at=?
		 WHERE id = (
		   SELECT id FROM jobs WHERE status='queued' AND scheduled_for <= ?
		   ORDER BY priority DESC, scheduled_for ASC, id ASC LIMIT 1
		 )
		 RETURNING id, name, series_id, book_id, args, status, priority, attempts, max_attempts,
		   scheduled_for, started_at, finished_at, duration_ms, trigger_src, message, result, log,
		   created_at, updated_at`, now, now, now)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

// RequeueRunningOnStart moves crashed running jobs back to queued.
func (d *DB) RequeueRunningOnStart(ctx context.Context) (int64, error) {
	now := Now()
	res, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='queued', message='requeued after restart', scheduled_for=?, updated_at=?
		 WHERE status='running'`, now, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// FinishJob marks a job succeeded with result JSON and message.
func (d *DB) FinishJob(ctx context.Context, id int64, startedAt string, result, message string, logTail string) error {
	now := Now()
	dur := durationMs(startedAt, now)
	_, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='succeeded', finished_at=?, duration_ms=?, result=?, message=?, log=?, updated_at=? WHERE id=?`,
		now, dur, result, message, logTail, now, id)
	return err
}

// RetryJob requeues a job after a failed attempt.
func (d *DB) RetryJob(ctx context.Context, id int64, scheduledFor, message, logTail string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='queued', scheduled_for=?, message=?, log=?, updated_at=? WHERE id=?`,
		scheduledFor, message, logTail, now, id)
	return err
}

// FailJob marks a job failed.
func (d *DB) FailJob(ctx context.Context, id int64, startedAt, message, logTail string) error {
	now := Now()
	dur := durationMs(startedAt, now)
	_, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='failed', finished_at=?, duration_ms=?, message=?, log=?, updated_at=? WHERE id=?`,
		now, dur, message, logTail, now, id)
	return err
}

// CancelJob marks a queued job cancelled.
func (d *DB) CancelJob(ctx context.Context, id int64, message string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='cancelled', finished_at=?, message=?, updated_at=? WHERE id=?`,
		now, message, now, id)
	return err
}

// SetJobCancelled marks a running job cancelled after ctx cancellation.
func (d *DB) SetJobCancelled(ctx context.Context, id int64, startedAt, message, logTail string) error {
	now := Now()
	dur := durationMs(startedAt, now)
	_, err := d.ExecContext(ctx,
		`UPDATE jobs SET status='cancelled', finished_at=?, duration_ms=?, message=?, log=?, updated_at=? WHERE id=?`,
		now, dur, message, logTail, now, id)
	return err
}

// UpdateJobLog updates the captured log tail.
func (d *DB) UpdateJobLog(ctx context.Context, id int64, logTail string) error {
	_, err := d.ExecContext(ctx, `UPDATE jobs SET log=?, updated_at=? WHERE id=?`, logTail, Now(), id)
	return err
}

// LastFinishedJob returns the most recent finished job of a name (nil if never).
func (d *DB) LastFinishedJob(ctx context.Context, name string) (*Job, error) {
	j, err := scanJob(d.QueryRowContext(ctx,
		jobSelect+` WHERE name = ? AND finished_at IS NOT NULL ORDER BY finished_at DESC, id DESC LIMIT 1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

// LastJobByName returns the newest job of a name regardless of status.
func (d *DB) LastJobByName(ctx context.Context, name string) (*Job, error) {
	j, err := scanJob(d.QueryRowContext(ctx,
		jobSelect+` WHERE name = ? ORDER BY id DESC LIMIT 1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

func durationMs(startedAt, finishedAt string) int64 {
	st, err1 := time.Parse(TimeFormat, startedAt)
	ft, err2 := time.Parse(TimeFormat, finishedAt)
	if err1 != nil || err2 != nil {
		return 0
	}
	ms := ft.Sub(st).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}
