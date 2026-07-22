package cronium

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type PostgresStore struct {
	db *sql.DB
}

func OpenPostgresStore(ctx context.Context, databaseURL string) (*PostgresStore, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	store := &PostgresStore{db: db}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *PostgresStore) Close() error {
	return s.db.Close()
}

func (s *PostgresStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *PostgresStore) migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schedules (
    id TEXT PRIMARY KEY,
    namespace TEXT NOT NULL,
    external_id TEXT NOT NULL,
    name TEXT NOT NULL,
    schedule_type TEXT NOT NULL,
    cron_expression TEXT NULL,
    timezone TEXT NOT NULL DEFAULT 'UTC',
    every_seconds INTEGER NULL,
    run_at TIMESTAMPTZ NULL,
    callback_url TEXT NOT NULL,
    callback_method TEXT NOT NULL DEFAULT 'POST',
    callback_headers JSONB NOT NULL DEFAULT '{}'::jsonb,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    retry_max_attempts INTEGER NOT NULL DEFAULT 3,
    retry_backoff_seconds JSONB NOT NULL DEFAULT '[30,120,300]'::jsonb,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    next_run_at TIMESTAMPTZ NULL,
    last_run_at TIMESTAMPTZ NULL,
    last_status TEXT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    paused_at TIMESTAMPTZ NULL,
    UNIQUE(namespace, external_id)
);

CREATE INDEX IF NOT EXISTS idx_schedules_due
    ON schedules (enabled, next_run_at)
    WHERE enabled = TRUE AND next_run_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS schedule_runs (
    id TEXT PRIMARY KEY,
    schedule_id TEXT NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,
    namespace TEXT NOT NULL,
    external_id TEXT NOT NULL,
    scheduled_at TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 1,
    next_attempt_at TIMESTAMPTZ NULL,
    idempotency_key TEXT NOT NULL,
    locked_at TIMESTAMPTZ NULL,
    locked_by TEXT NULL,
    callback_status_code INTEGER NULL,
    callback_response_body TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    dispatched_at TIMESTAMPTZ NULL,
    UNIQUE(schedule_id, scheduled_at),
    UNIQUE(idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_schedule_runs_runnable
    ON schedule_runs (status, next_attempt_at, scheduled_at);

CREATE INDEX IF NOT EXISTS idx_schedule_runs_stale_lock
    ON schedule_runs (status, locked_at)
    WHERE status = 'dispatching';

CREATE INDEX IF NOT EXISTS idx_schedule_runs_schedule_created
    ON schedule_runs (schedule_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_schedule_runs_created
    ON schedule_runs (created_at DESC);
`)
	return err
}

func (s *PostgresStore) CreateSchedule(input ScheduleInput, now time.Time) (Schedule, error) {
	schedule, err := NewSchedule(input, now)
	if err != nil {
		return Schedule{}, err
	}
	_, err = s.db.Exec(insertScheduleSQL(),
		schedule.ID,
		schedule.Namespace,
		schedule.ExternalID,
		schedule.Name,
		schedule.Schedule.Type,
		nullString(schedule.Schedule.Expression),
		schedule.Schedule.Timezone,
		nullInt(schedule.Schedule.EverySeconds),
		nullTimePtr(schedule.Schedule.RunAt),
		schedule.Callback.URL,
		schedule.Callback.Method,
		jsonBytes(schedule.Callback.Headers),
		jsonBytes(schedule.Payload),
		schedule.Retry.MaxAttempts,
		jsonBytes(schedule.Retry.BackoffSeconds),
		schedule.Enabled,
		nullTimePtr(schedule.NextRunAt),
		nullTimePtr(schedule.LastRunAt),
		nullString(schedule.LastStatus),
		jsonBytes(schedule.Metadata),
		schedule.CreatedAt,
		schedule.UpdatedAt,
		nullTimePtr(schedule.PausedAt),
	)
	if isUniqueViolation(err) {
		return Schedule{}, ErrConflict
	}
	return schedule, err
}

func (s *PostgresStore) UpdateSchedule(id string, input ScheduleInput, now time.Time) (Schedule, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Schedule{}, err
	}
	defer rollbackQuietly(tx)

	existing, err := scanSchedule(tx.QueryRow(selectScheduleSQL()+" WHERE id = $1 FOR UPDATE", id))
	if err != nil {
		return Schedule{}, err
	}
	if err := existing.Apply(input, now); err != nil {
		return Schedule{}, err
	}
	result, err := tx.Exec(`
UPDATE schedules SET
    namespace = $2,
    external_id = $3,
    name = $4,
    schedule_type = $5,
    cron_expression = $6,
    timezone = $7,
    every_seconds = $8,
    run_at = $9,
    callback_url = $10,
    callback_method = $11,
    callback_headers = $12,
    payload = $13,
    retry_max_attempts = $14,
    retry_backoff_seconds = $15,
    enabled = $16,
    next_run_at = $17,
    metadata = $18,
    updated_at = $19,
    paused_at = $20
WHERE id = $1`,
		existing.ID,
		existing.Namespace,
		existing.ExternalID,
		existing.Name,
		existing.Schedule.Type,
		nullString(existing.Schedule.Expression),
		existing.Schedule.Timezone,
		nullInt(existing.Schedule.EverySeconds),
		nullTimePtr(existing.Schedule.RunAt),
		existing.Callback.URL,
		existing.Callback.Method,
		jsonBytes(existing.Callback.Headers),
		jsonBytes(existing.Payload),
		existing.Retry.MaxAttempts,
		jsonBytes(existing.Retry.BackoffSeconds),
		existing.Enabled,
		nullTimePtr(existing.NextRunAt),
		jsonBytes(existing.Metadata),
		existing.UpdatedAt,
		nullTimePtr(existing.PausedAt),
	)
	if isUniqueViolation(err) {
		return Schedule{}, ErrConflict
	}
	if err != nil {
		return Schedule{}, err
	}
	affected, err := result.RowsAffected()
	if err == nil && affected == 0 {
		return Schedule{}, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return Schedule{}, err
	}
	return existing, nil
}

func (s *PostgresStore) GetSchedule(id string) (Schedule, error) {
	row := s.db.QueryRow(selectScheduleSQL()+" WHERE id = $1", id)
	return scanSchedule(row)
}

func (s *PostgresStore) ListSchedules() []Schedule {
	rows, err := s.db.Query(selectScheduleSQL() + " ORDER BY next_run_at ASC NULLS LAST, created_at DESC")
	if err != nil {
		return []Schedule{}
	}
	defer rows.Close()
	return scanSchedules(rows)
}

func (s *PostgresStore) DeleteSchedule(id string) error {
	result, err := s.db.Exec("DELETE FROM schedules WHERE id = $1", id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err == nil && affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) SetScheduleEnabled(id string, enabled bool, now time.Time) (Schedule, error) {
	schedule, err := s.GetSchedule(id)
	if err != nil {
		return Schedule{}, err
	}
	schedule.Enabled = enabled
	schedule.UpdatedAt = now.UTC()
	if enabled {
		schedule.PausedAt = nil
		schedule.NextRunAt = schedule.ComputeNextRun(now)
	} else {
		pausedAt := now.UTC()
		schedule.PausedAt = &pausedAt
		schedule.NextRunAt = nil
	}
	_, err = s.db.Exec(`
UPDATE schedules
SET enabled = $2, next_run_at = $3, updated_at = $4, paused_at = $5
WHERE id = $1`,
		id,
		schedule.Enabled,
		nullTimePtr(schedule.NextRunAt),
		schedule.UpdatedAt,
		nullTimePtr(schedule.PausedAt),
	)
	if err != nil {
		return Schedule{}, err
	}
	return schedule, nil
}

func (s *PostgresStore) ClaimDueRuns(now time.Time, limit int) ([]ScheduleRun, error) {
	if limit < 1 {
		limit = 100
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollbackQuietly(tx)

	rows, err := tx.Query(selectScheduleSQL()+`
 WHERE enabled = TRUE AND next_run_at IS NOT NULL AND next_run_at <= $1
 ORDER BY next_run_at ASC
 LIMIT $2
 FOR UPDATE SKIP LOCKED`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	schedules := scanSchedules(rows)
	_ = rows.Close()

	claimed := make([]ScheduleRun, 0, len(schedules))
	for _, schedule := range schedules {
		if schedule.NextRunAt == nil {
			continue
		}
		scheduledAt := schedule.NextRunAt.UTC()
		run := newRun(schedule, scheduledAt, now)
		inserted, err := insertRunTx(tx, run)
		if err != nil {
			return nil, err
		}
		if inserted {
			claimed = append(claimed, run)
			schedule.LastRunAt = &scheduledAt
			schedule.LastStatus = RunPending
		}
		schedule.NextRunAt = schedule.ComputeFollowingRun(scheduledAt)
		schedule.UpdatedAt = now.UTC()
		if _, err := tx.Exec(`
UPDATE schedules
SET next_run_at = $2, last_run_at = $3, last_status = $4, updated_at = $5
WHERE id = $1`,
			schedule.ID,
			nullTimePtr(schedule.NextRunAt),
			nullTimePtr(schedule.LastRunAt),
			nullString(schedule.LastStatus),
			schedule.UpdatedAt,
		); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

func (s *PostgresStore) ClaimRunnableRuns(now time.Time, workerID string, limit int) ([]ScheduleRun, error) {
	if limit < 1 {
		limit = 100
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollbackQuietly(tx)

	rows, err := tx.Query(selectRunSQL()+`
 WHERE (status = $1 AND (next_attempt_at IS NULL OR next_attempt_at <= $2))
    OR (status = $4 AND locked_at IS NOT NULL AND locked_at <= $2 - INTERVAL '5 minutes')
 ORDER BY scheduled_at ASC
 LIMIT $3
 FOR UPDATE SKIP LOCKED`, RunPending, now.UTC(), limit, RunDispatching)
	if err != nil {
		return nil, err
	}
	runs := scanRuns(rows)
	_ = rows.Close()

	for index, run := range runs {
		wasPending := run.Status == RunPending
		run.Status = RunDispatching
		if wasPending {
			run.AttemptCount++
		}
		run.LockedBy = workerID
		lockedAt := now.UTC()
		run.LockedAt = &lockedAt
		run.UpdatedAt = lockedAt
		if _, err := tx.Exec(`
UPDATE schedule_runs
SET status = $2, attempt_count = $3, locked_at = $4, locked_by = $5, updated_at = $6
WHERE id = $1`,
			run.ID,
			run.Status,
			run.AttemptCount,
			nullTimePtr(run.LockedAt),
			run.LockedBy,
			run.UpdatedAt,
		); err != nil {
			return nil, err
		}
		runs[index] = run
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return runs, nil
}

func (s *PostgresStore) CompleteRun(runID string, statusCode int, body string, errMessage string, now time.Time) (ScheduleRun, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ScheduleRun{}, err
	}
	defer rollbackQuietly(tx)

	run, err := scanRun(tx.QueryRow(selectRunSQL()+" WHERE id = $1 FOR UPDATE", runID))
	if err != nil {
		return ScheduleRun{}, err
	}
	schedule, err := scanSchedule(tx.QueryRow(selectScheduleSQL()+" WHERE id = $1 FOR UPDATE", run.ScheduleID))
	if err != nil {
		return ScheduleRun{}, err
	}

	run.CallbackResponseBody = truncate(body, 4096)
	run.ErrorMessage = truncate(errMessage, 2048)
	run.UpdatedAt = now.UTC()
	var dispatchedAt *time.Time
	var nextAttemptAt *time.Time
	if errMessage == "" && statusCode >= 200 && statusCode < 300 {
		run.Status = RunDispatched
		dispatched := now.UTC()
		dispatchedAt = &dispatched
		run.DispatchedAt = dispatchedAt
		schedule.LastStatus = RunDispatched
	} else if run.AttemptCount < run.MaxAttempts {
		run.Status = RunPending
		next := now.Add(backoffForAttempt(schedule.Retry, run.AttemptCount)).UTC()
		nextAttemptAt = &next
		run.NextAttemptAt = nextAttemptAt
		schedule.LastStatus = RunPending
	} else {
		run.Status = RunFailed
		schedule.LastStatus = RunFailed
	}

	if _, err := tx.Exec(`
UPDATE schedule_runs
SET status = $2,
    next_attempt_at = $3,
    callback_status_code = $4,
    callback_response_body = $5,
    error_message = $6,
    updated_at = $7,
    dispatched_at = $8
WHERE id = $1`,
		run.ID,
		run.Status,
		nullTimePtr(nextAttemptAt),
		nullInt(statusCode),
		run.CallbackResponseBody,
		run.ErrorMessage,
		run.UpdatedAt,
		nullTimePtr(dispatchedAt),
	); err != nil {
		return ScheduleRun{}, err
	}
	if _, err := tx.Exec("UPDATE schedules SET last_status = $2, updated_at = $3 WHERE id = $1", schedule.ID, schedule.LastStatus, now.UTC()); err != nil {
		return ScheduleRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduleRun{}, err
	}
	if statusCode > 0 {
		run.CallbackStatusCode = &statusCode
	}
	return run, nil
}

func (s *PostgresStore) TriggerRun(scheduleID string, scheduledAt time.Time, now time.Time) (ScheduleRun, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ScheduleRun{}, err
	}
	defer rollbackQuietly(tx)

	schedule, err := scanSchedule(tx.QueryRow(selectScheduleSQL()+" WHERE id = $1 FOR UPDATE", scheduleID))
	if err != nil {
		return ScheduleRun{}, err
	}
	run := newRun(schedule, scheduledAt.UTC(), now)
	inserted, err := insertRunTx(tx, run)
	if err != nil {
		return ScheduleRun{}, err
	}
	if !inserted {
		existing, err := scanRun(tx.QueryRow(selectRunSQL()+" WHERE schedule_id = $1 AND scheduled_at = $2", scheduleID, scheduledAt.UTC()))
		if err != nil {
			return ScheduleRun{}, err
		}
		if err := tx.Commit(); err != nil {
			return ScheduleRun{}, err
		}
		return existing, nil
	}
	if _, err := tx.Exec(`
UPDATE schedules
SET last_run_at = $2, last_status = $3, updated_at = $4
WHERE id = $1`,
		schedule.ID,
		run.ScheduledAt,
		RunPending,
		now.UTC(),
	); err != nil {
		return ScheduleRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduleRun{}, err
	}
	return run, nil
}

func (s *PostgresStore) GetRun(id string) (ScheduleRun, error) {
	return scanRun(s.db.QueryRow(selectRunSQL()+" WHERE id = $1", id))
}

func (s *PostgresStore) ListRuns(filter RunFilter) []ScheduleRun {
	limit := filter.Limit
	if limit < 1 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if filter.ScheduleID != "" {
		rows, err = s.db.Query(selectRunSQL()+" WHERE schedule_id = $1 ORDER BY created_at DESC LIMIT $2", filter.ScheduleID, limit)
	} else {
		rows, err = s.db.Query(selectRunSQL()+" ORDER BY created_at DESC LIMIT $1", limit)
	}
	if err != nil {
		return []ScheduleRun{}
	}
	defer rows.Close()
	return scanRuns(rows)
}

func (s *PostgresStore) Overview(now time.Time) Overview {
	overview := Overview{
		StatusDistribution: map[string]int{
			RunPending:     0,
			RunDispatching: 0,
			RunDispatched:  0,
			RunFailed:      0,
		},
	}
	_ = s.db.QueryRow("SELECT COUNT(*), COUNT(*) FILTER (WHERE enabled = TRUE) FROM schedules").Scan(&overview.TotalSchedules, &overview.ActiveSchedules)
	var nextRunAt sql.NullTime
	if s.db.QueryRow("SELECT next_run_at FROM schedules WHERE enabled = TRUE AND next_run_at IS NOT NULL ORDER BY next_run_at ASC LIMIT 1").Scan(&nextRunAt) == nil && nextRunAt.Valid {
		value := nextRunAt.Time.UTC()
		overview.NextRunAt = &value
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	_ = s.db.QueryRow(`
SELECT
    COUNT(*) FILTER (WHERE status = 'dispatched' AND created_at >= $1),
    COUNT(*) FILTER (WHERE status = 'failed' AND created_at >= $1),
    COUNT(*) FILTER (WHERE status IN ('pending', 'dispatching'))
FROM schedule_runs`, today).Scan(&overview.DispatchedToday, &overview.FailedToday, &overview.PendingRuns)

	statusRows, err := s.db.Query("SELECT status, COUNT(*) FROM schedule_runs GROUP BY status")
	if err == nil {
		defer statusRows.Close()
		for statusRows.Next() {
			var status string
			var count int
			if statusRows.Scan(&status, &count) == nil {
				overview.StatusDistribution[status] = count
			}
		}
	}
	overview.RecentRuns = s.ListRuns(RunFilter{Limit: 8})
	rows, err := s.db.Query(selectScheduleSQL() + " ORDER BY next_run_at ASC NULLS LAST, created_at DESC LIMIT 5")
	if err == nil {
		defer rows.Close()
		overview.UpcomingSchedules = scanSchedules(rows)
	}
	overview.RunsByDay = s.runsByDay(now.UTC())
	return overview
}

func (s *PostgresStore) runsByDay(now time.Time) []RunsByDay {
	result := make([]RunsByDay, 0, 14)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -13)
	for i := 0; i < 14; i++ {
		day := start.AddDate(0, 0, i)
		result = append(result, RunsByDay{Date: day.Format("2006-01-02")})
	}
	rows, err := s.db.Query(`
SELECT date_trunc('day', created_at)::date::text AS day,
       COUNT(*) AS total,
       COUNT(*) FILTER (WHERE status = 'dispatched') AS dispatched,
       COUNT(*) FILTER (WHERE status = 'failed') AS failed
FROM schedule_runs
WHERE created_at >= $1
GROUP BY day
ORDER BY day`, start)
	if err != nil {
		return result
	}
	defer rows.Close()
	byDate := map[string]RunsByDay{}
	for rows.Next() {
		var day RunsByDay
		if rows.Scan(&day.Date, &day.Total, &day.Dispatched, &day.Failed) == nil {
			byDate[day.Date] = day
		}
	}
	for index, day := range result {
		if replacement, ok := byDate[day.Date]; ok {
			result[index] = replacement
		}
	}
	return result
}

func insertRunTx(tx *sql.Tx, run ScheduleRun) (bool, error) {
	result, err := tx.Exec(`
INSERT INTO schedule_runs (
    id, schedule_id, namespace, external_id, scheduled_at, status, attempt_count,
    max_attempts, next_attempt_at, idempotency_key, locked_at, locked_by,
    callback_status_code, callback_response_body, error_message, payload,
    created_at, updated_at, dispatched_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15, $16,
    $17, $18, $19
) ON CONFLICT (schedule_id, scheduled_at) DO NOTHING`,
		run.ID,
		run.ScheduleID,
		run.Namespace,
		run.ExternalID,
		run.ScheduledAt,
		run.Status,
		run.AttemptCount,
		run.MaxAttempts,
		nullTimePtr(run.NextAttemptAt),
		run.IdempotencyKey,
		nullTimePtr(run.LockedAt),
		nullString(run.LockedBy),
		nullIntPtr(run.CallbackStatusCode),
		run.CallbackResponseBody,
		run.ErrorMessage,
		jsonBytes(run.Payload),
		run.CreatedAt,
		run.UpdatedAt,
		nullTimePtr(run.DispatchedAt),
	)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return err == nil && affected > 0, err
}

func selectScheduleSQL() string {
	return `SELECT
    id, namespace, external_id, name, schedule_type, cron_expression, timezone,
    every_seconds, run_at, callback_url, callback_method, callback_headers,
    payload, retry_max_attempts, retry_backoff_seconds, enabled, next_run_at,
    last_run_at, last_status, metadata, created_at, updated_at, paused_at
FROM schedules`
}

func insertScheduleSQL() string {
	return `INSERT INTO schedules (
    id, namespace, external_id, name, schedule_type, cron_expression, timezone,
    every_seconds, run_at, callback_url, callback_method, callback_headers,
    payload, retry_max_attempts, retry_backoff_seconds, enabled, next_run_at,
    last_run_at, last_status, metadata, created_at, updated_at, paused_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15, $16, $17,
    $18, $19, $20, $21, $22, $23
)`
}

func selectRunSQL() string {
	return `SELECT
    id, schedule_id, namespace, external_id, scheduled_at, status, attempt_count,
    max_attempts, next_attempt_at, idempotency_key, locked_at, locked_by,
    callback_status_code, callback_response_body, error_message, payload,
    created_at, updated_at, dispatched_at
FROM schedule_runs`
}

type scanner interface {
	Scan(dest ...any) error
}

func scanSchedule(row scanner) (Schedule, error) {
	var schedule Schedule
	var expression sql.NullString
	var everySeconds sql.NullInt64
	var runAt, nextRunAt, lastRunAt, pausedAt sql.NullTime
	var lastStatus sql.NullString
	var callbackHeaders, payload, retryBackoff, metadata []byte
	err := row.Scan(
		&schedule.ID,
		&schedule.Namespace,
		&schedule.ExternalID,
		&schedule.Name,
		&schedule.Schedule.Type,
		&expression,
		&schedule.Schedule.Timezone,
		&everySeconds,
		&runAt,
		&schedule.Callback.URL,
		&schedule.Callback.Method,
		&callbackHeaders,
		&payload,
		&schedule.Retry.MaxAttempts,
		&retryBackoff,
		&schedule.Enabled,
		&nextRunAt,
		&lastRunAt,
		&lastStatus,
		&metadata,
		&schedule.CreatedAt,
		&schedule.UpdatedAt,
		&pausedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Schedule{}, ErrNotFound
	}
	if err != nil {
		return Schedule{}, err
	}
	if expression.Valid {
		schedule.Schedule.Expression = expression.String
	}
	if everySeconds.Valid {
		schedule.Schedule.EverySeconds = int(everySeconds.Int64)
	}
	if runAt.Valid {
		value := runAt.Time.UTC()
		schedule.Schedule.RunAt = &value
	}
	if nextRunAt.Valid {
		value := nextRunAt.Time.UTC()
		schedule.NextRunAt = &value
	}
	if lastRunAt.Valid {
		value := lastRunAt.Time.UTC()
		schedule.LastRunAt = &value
	}
	if pausedAt.Valid {
		value := pausedAt.Time.UTC()
		schedule.PausedAt = &value
	}
	if lastStatus.Valid {
		schedule.LastStatus = lastStatus.String
	}
	decodeJSONBytes(callbackHeaders, &schedule.Callback.Headers)
	decodeJSONBytes(payload, &schedule.Payload)
	decodeJSONBytes(retryBackoff, &schedule.Retry.BackoffSeconds)
	decodeJSONBytes(metadata, &schedule.Metadata)
	return schedule, nil
}

func scanSchedules(rows *sql.Rows) []Schedule {
	defer rows.Close()
	items := []Schedule{}
	for rows.Next() {
		schedule, err := scanSchedule(rows)
		if err == nil {
			items = append(items, schedule)
		}
	}
	return items
}

func scanRun(row scanner) (ScheduleRun, error) {
	var run ScheduleRun
	var nextAttemptAt, lockedAt, dispatchedAt sql.NullTime
	var lockedBy sql.NullString
	var statusCode sql.NullInt64
	var payload []byte
	err := row.Scan(
		&run.ID,
		&run.ScheduleID,
		&run.Namespace,
		&run.ExternalID,
		&run.ScheduledAt,
		&run.Status,
		&run.AttemptCount,
		&run.MaxAttempts,
		&nextAttemptAt,
		&run.IdempotencyKey,
		&lockedAt,
		&lockedBy,
		&statusCode,
		&run.CallbackResponseBody,
		&run.ErrorMessage,
		&payload,
		&run.CreatedAt,
		&run.UpdatedAt,
		&dispatchedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleRun{}, ErrNotFound
	}
	if err != nil {
		return ScheduleRun{}, err
	}
	if nextAttemptAt.Valid {
		value := nextAttemptAt.Time.UTC()
		run.NextAttemptAt = &value
	}
	if lockedAt.Valid {
		value := lockedAt.Time.UTC()
		run.LockedAt = &value
	}
	if dispatchedAt.Valid {
		value := dispatchedAt.Time.UTC()
		run.DispatchedAt = &value
	}
	if lockedBy.Valid {
		run.LockedBy = lockedBy.String
	}
	if statusCode.Valid {
		value := int(statusCode.Int64)
		run.CallbackStatusCode = &value
	}
	decodeJSONBytes(payload, &run.Payload)
	return run, nil
}

func scanRuns(rows *sql.Rows) []ScheduleRun {
	defer rows.Close()
	items := []ScheduleRun{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err == nil {
			items = append(items, run)
		}
	}
	return items
}

func jsonBytes(value any) []byte {
	if value == nil {
		return []byte("{}")
	}
	body, err := json.Marshal(value)
	if err != nil {
		return []byte("{}")
	}
	return body
}

func decodeJSONBytes(body []byte, target any) {
	if len(body) == 0 {
		return
	}
	_ = json.Unmarshal(body, target)
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullInt(value int) any {
	if value == 0 {
		return nil
	}
	return value
}

func nullIntPtr(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullTimePtr(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC()
}

func rollbackQuietly(tx *sql.Tx) {
	_ = tx.Rollback()
}

func isUniqueViolation(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLSTATE 23505") || strings.Contains(err.Error(), "duplicate key"))
}
