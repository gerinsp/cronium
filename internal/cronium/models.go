package cronium

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const (
	ScheduleTypeCron     = "cron"
	ScheduleTypeInterval = "interval"
	ScheduleTypeOnce     = "once"

	RunPending     = "pending"
	RunDispatching = "dispatching"
	RunDispatched  = "dispatched"
	RunFailed      = "failed"
)

var cronParser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

type Schedule struct {
	ID         string                 `json:"id"`
	Namespace  string                 `json:"namespace"`
	ExternalID string                 `json:"external_id"`
	Name       string                 `json:"name"`
	Schedule   ScheduleSpec           `json:"schedule"`
	Callback   CallbackSpec           `json:"callback"`
	Payload    map[string]any         `json:"payload,omitempty"`
	Retry      RetryPolicy            `json:"retry"`
	Enabled    bool                   `json:"enabled"`
	NextRunAt  *time.Time             `json:"next_run_at,omitempty"`
	LastRunAt  *time.Time             `json:"last_run_at,omitempty"`
	LastStatus string                 `json:"last_status,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	CreatedAt  time.Time              `json:"created_at"`
	UpdatedAt  time.Time              `json:"updated_at"`
	PausedAt   *time.Time             `json:"paused_at,omitempty"`
}

type ScheduleSpec struct {
	Type         string     `json:"type"`
	Expression   string     `json:"expression,omitempty"`
	Timezone     string     `json:"timezone,omitempty"`
	EverySeconds int        `json:"every_seconds,omitempty"`
	RunAt        *time.Time `json:"run_at,omitempty"`
}

type CallbackSpec struct {
	URL     string            `json:"url"`
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type RetryPolicy struct {
	MaxAttempts    int   `json:"max_attempts"`
	BackoffSeconds []int `json:"backoff_seconds,omitempty"`
}

type ScheduleRun struct {
	ID                   string         `json:"id"`
	ScheduleID           string         `json:"schedule_id"`
	Namespace            string         `json:"namespace"`
	ExternalID           string         `json:"external_id"`
	ScheduledAt          time.Time      `json:"scheduled_at"`
	Status               string         `json:"status"`
	AttemptCount         int            `json:"attempt_count"`
	MaxAttempts          int            `json:"max_attempts"`
	NextAttemptAt        *time.Time     `json:"next_attempt_at,omitempty"`
	IdempotencyKey       string         `json:"idempotency_key"`
	LockedAt             *time.Time     `json:"locked_at,omitempty"`
	LockedBy             string         `json:"locked_by,omitempty"`
	CallbackStatusCode   *int           `json:"callback_status_code,omitempty"`
	CallbackResponseBody string         `json:"callback_response_body,omitempty"`
	ErrorMessage         string         `json:"error_message,omitempty"`
	Payload              map[string]any `json:"payload,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	DispatchedAt         *time.Time     `json:"dispatched_at,omitempty"`
}

type ScheduleInput struct {
	Namespace  string                 `json:"namespace"`
	ExternalID string                 `json:"external_id"`
	Name       string                 `json:"name"`
	Schedule   ScheduleSpec           `json:"schedule"`
	Callback   CallbackSpec           `json:"callback"`
	Payload    map[string]any         `json:"payload"`
	Retry      RetryPolicy            `json:"retry"`
	Enabled    *bool                  `json:"enabled"`
	Metadata   map[string]interface{} `json:"metadata"`
}

type DispatchEvent struct {
	Event          string         `json:"event"`
	RunID          string         `json:"run_id"`
	ScheduleID     string         `json:"schedule_id"`
	Namespace      string         `json:"namespace"`
	ExternalID     string         `json:"external_id"`
	ScheduledAt    time.Time      `json:"scheduled_at"`
	IdempotencyKey string         `json:"idempotency_key"`
	Payload        map[string]any `json:"payload,omitempty"`
}

func NewSchedule(input ScheduleInput, now time.Time) (Schedule, error) {
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	schedule := Schedule{
		ID:         newID("sch"),
		Namespace:  cleanDefault(input.Namespace, "default"),
		ExternalID: strings.TrimSpace(input.ExternalID),
		Name:       strings.TrimSpace(input.Name),
		Schedule:   input.Schedule,
		Callback:   input.Callback,
		Payload:    input.Payload,
		Retry:      normalizeRetry(input.Retry),
		Enabled:    enabled,
		Metadata:   input.Metadata,
		CreatedAt:  now.UTC(),
		UpdatedAt:  now.UTC(),
	}
	if schedule.ExternalID == "" {
		schedule.ExternalID = schedule.ID
	}
	if schedule.Name == "" {
		schedule.Name = schedule.ExternalID
	}
	if err := schedule.NormalizeAndValidate(now); err != nil {
		return Schedule{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	return schedule, nil
}

func (s *Schedule) Apply(input ScheduleInput, now time.Time) error {
	previousSchedule := s.Schedule
	previousEnabled := s.Enabled
	previousNextRunAt := s.NextRunAt
	if input.Namespace != "" {
		s.Namespace = cleanDefault(input.Namespace, "default")
	}
	if strings.TrimSpace(input.ExternalID) != "" {
		s.ExternalID = strings.TrimSpace(input.ExternalID)
	}
	if strings.TrimSpace(input.Name) != "" {
		s.Name = strings.TrimSpace(input.Name)
	}
	s.Schedule = input.Schedule
	s.Callback = input.Callback
	s.Payload = input.Payload
	s.Retry = normalizeRetry(input.Retry)
	if input.Enabled != nil {
		s.Enabled = *input.Enabled
	}
	s.Metadata = input.Metadata
	s.UpdatedAt = now.UTC()
	if err := s.NormalizeAndValidate(now); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if previousEnabled == s.Enabled && sameScheduleTiming(previousSchedule, s.Schedule) {
		s.NextRunAt = previousNextRunAt
	}
	return nil
}

func sameScheduleTiming(left ScheduleSpec, right ScheduleSpec) bool {
	if left.Type != right.Type ||
		left.Expression != right.Expression ||
		left.Timezone != right.Timezone ||
		left.EverySeconds != right.EverySeconds {
		return false
	}
	if left.RunAt == nil || right.RunAt == nil {
		return left.RunAt == nil && right.RunAt == nil
	}
	return left.RunAt.Equal(*right.RunAt)
}

func (s *Schedule) NormalizeAndValidate(now time.Time) error {
	s.Namespace = cleanDefault(s.Namespace, "default")
	if len(s.Namespace) > 128 {
		return errors.New("namespace must not exceed 128 characters")
	}
	if len(s.ExternalID) > 256 {
		return errors.New("external_id must not exceed 256 characters")
	}
	if len(s.Name) > 256 {
		return errors.New("name must not exceed 256 characters")
	}
	s.Schedule.Type = strings.ToLower(strings.TrimSpace(s.Schedule.Type))
	if s.Schedule.Type == "" {
		s.Schedule.Type = ScheduleTypeCron
	}
	if s.Schedule.Timezone == "" {
		s.Schedule.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(s.Schedule.Timezone); err != nil {
		return fmt.Errorf("invalid schedule.timezone: %w", err)
	}
	if s.Callback.Method == "" {
		s.Callback.Method = http.MethodPost
	}
	s.Callback.Method = strings.ToUpper(strings.TrimSpace(s.Callback.Method))
	if s.Callback.Method != http.MethodPost && s.Callback.Method != http.MethodPut && s.Callback.Method != http.MethodPatch {
		return errors.New("callback.method must be POST, PUT, or PATCH")
	}
	if strings.TrimSpace(s.Callback.URL) == "" {
		return errors.New("callback.url is required")
	}
	s.Callback.URL = strings.TrimSpace(s.Callback.URL)
	if len(s.Callback.URL) > 2048 {
		return errors.New("callback.url must not exceed 2048 characters")
	}
	callbackURL, err := url.ParseRequestURI(s.Callback.URL)
	if err != nil || (callbackURL.Scheme != "http" && callbackURL.Scheme != "https") || callbackURL.Host == "" {
		return errors.New("callback.url must be an absolute HTTP or HTTPS URL")
	}
	if callbackURL.User != nil {
		return errors.New("callback.url must not contain embedded credentials")
	}
	if len(s.Callback.Headers) > 32 {
		return errors.New("callback.headers must not contain more than 32 entries")
	}
	for key, value := range s.Callback.Headers {
		if strings.TrimSpace(key) == "" || len(key) > 128 || http.CanonicalHeaderKey(key) == "" || strings.ContainsAny(key, "\r\n") {
			return errors.New("callback.headers contains an invalid header name")
		}
		if len(value) > 4096 || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("callback.headers.%s contains an invalid value", key)
		}
		switch strings.ToLower(key) {
		case "content-length", "transfer-encoding", "connection", "host",
			"x-cronium-event", "x-cronium-run-id", "x-cronium-timestamp",
			"x-cronium-signature", "idempotency-key":
			return fmt.Errorf("callback.headers.%s is reserved", key)
		}
	}
	if s.Retry.MaxAttempts > 100 {
		return errors.New("retry.max_attempts must not exceed 100")
	}
	if len(s.Retry.BackoffSeconds) > 100 {
		return errors.New("retry.backoff_seconds must not contain more than 100 entries")
	}
	for _, seconds := range s.Retry.BackoffSeconds {
		if seconds < 1 || seconds > 86400 {
			return errors.New("retry.backoff_seconds values must be between 1 and 86400")
		}
	}
	switch s.Schedule.Type {
	case ScheduleTypeCron:
		if strings.TrimSpace(s.Schedule.Expression) == "" {
			return errors.New("schedule.expression is required for cron schedules")
		}
		if _, err := cronParser.Parse(s.Schedule.Expression); err != nil {
			return fmt.Errorf("invalid cron expression: %w", err)
		}
	case ScheduleTypeInterval:
		if s.Schedule.EverySeconds < 1 || s.Schedule.EverySeconds > 31536000 {
			return errors.New("schedule.every_seconds must be between 1 and 31536000")
		}
	case ScheduleTypeOnce:
		if s.Schedule.RunAt == nil {
			return errors.New("schedule.run_at is required for once schedules")
		}
	default:
		return errors.New("schedule.type must be cron, interval, or once")
	}
	next := s.ComputeNextRun(now)
	s.NextRunAt = next
	return nil
}

func (s Schedule) ComputeNextRun(from time.Time) *time.Time {
	if !s.Enabled || s.PausedAt != nil {
		return nil
	}
	location, err := time.LoadLocation(s.Schedule.Timezone)
	if err != nil {
		location = time.UTC
	}
	from = from.UTC()
	switch s.Schedule.Type {
	case ScheduleTypeCron:
		parsed, err := cronParser.Parse(s.Schedule.Expression)
		if err != nil {
			return nil
		}
		next := parsed.Next(from.In(location)).UTC()
		return &next
	case ScheduleTypeInterval:
		next := from.Add(time.Duration(s.Schedule.EverySeconds) * time.Second).UTC()
		return &next
	case ScheduleTypeOnce:
		if s.Schedule.RunAt == nil {
			return nil
		}
		runAt := s.Schedule.RunAt.UTC()
		if runAt.Before(from) && !runAt.Equal(from) {
			return nil
		}
		return &runAt
	default:
		return nil
	}
}

func (s Schedule) ComputeFollowingRun(scheduledAt time.Time) *time.Time {
	if s.Schedule.Type == ScheduleTypeOnce {
		return nil
	}
	return s.ComputeNextRun(scheduledAt)
}

func newRun(schedule Schedule, scheduledAt time.Time, now time.Time) ScheduleRun {
	maxAttempts := schedule.Retry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	return ScheduleRun{
		ID:            newID("run"),
		ScheduleID:    schedule.ID,
		Namespace:     schedule.Namespace,
		ExternalID:    schedule.ExternalID,
		ScheduledAt:   scheduledAt.UTC(),
		Status:        RunPending,
		MaxAttempts:   maxAttempts,
		NextAttemptAt: ptrTime(now.UTC()),
		IdempotencyKey: fmt.Sprintf(
			"cronium|schedule=%s|scheduled_at=%s",
			schedule.ID,
			scheduledAt.UTC().Format(time.RFC3339),
		),
		Payload:   schedule.Payload,
		CreatedAt: now.UTC(),
		UpdatedAt: now.UTC(),
	}
}

func normalizeRetry(retry RetryPolicy) RetryPolicy {
	if retry.MaxAttempts < 1 {
		retry.MaxAttempts = 3
	}
	if len(retry.BackoffSeconds) == 0 {
		retry.BackoffSeconds = []int{30, 120, 300}
	}
	return retry
}

func backoffForAttempt(retry RetryPolicy, attempt int) time.Duration {
	if len(retry.BackoffSeconds) == 0 {
		return 30 * time.Second
	}
	index := attempt - 1
	if index < 0 {
		index = 0
	}
	if index >= len(retry.BackoffSeconds) {
		index = len(retry.BackoffSeconds) - 1
	}
	seconds := retry.BackoffSeconds[index]
	if seconds < 1 {
		seconds = 1
	}
	return time.Duration(seconds) * time.Second
}

func newID(prefix string) string {
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(bytes[:])
}

func cleanDefault(value string, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}

func ptrTime(value time.Time) *time.Time {
	return &value
}
