package cronium

import (
	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
	"time"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrInvalidInput = errors.New("invalid input")
)

const RunLockTimeout = 5 * time.Minute

type Store interface {
	CreateSchedule(input ScheduleInput, now time.Time) (Schedule, error)
	UpdateSchedule(id string, input ScheduleInput, now time.Time) (Schedule, error)
	GetSchedule(id string) (Schedule, error)
	ListSchedules() []Schedule
	DeleteSchedule(id string) error
	SetScheduleEnabled(id string, enabled bool, now time.Time) (Schedule, error)
	ClaimDueRuns(now time.Time, limit int) ([]ScheduleRun, error)
	ClaimRunnableRuns(now time.Time, workerID string, limit int) ([]ScheduleRun, error)
	CompleteRun(runID string, statusCode int, body string, errMessage string, now time.Time) (ScheduleRun, error)
	TriggerRun(scheduleID string, scheduledAt time.Time, now time.Time) (ScheduleRun, error)
	GetRun(id string) (ScheduleRun, error)
	ListRuns(filter RunFilter) []ScheduleRun
	Overview(now time.Time) Overview
}

type RunFilter struct {
	ScheduleID string
	Limit      int
}

type Overview struct {
	TotalSchedules     int            `json:"total_schedules"`
	ActiveSchedules    int            `json:"active_schedules"`
	DispatchedToday    int            `json:"dispatched_today"`
	FailedToday        int            `json:"failed_today"`
	PendingRuns        int            `json:"pending_runs"`
	NextRunAt          *time.Time     `json:"next_run_at,omitempty"`
	RecentRuns         []ScheduleRun  `json:"recent_runs"`
	UpcomingSchedules  []Schedule     `json:"upcoming_schedules"`
	RunsByDay          []RunsByDay    `json:"runs_by_day"`
	StatusDistribution map[string]int `json:"status_distribution"`
}

type RunsByDay struct {
	Date       string `json:"date"`
	Total      int    `json:"total"`
	Dispatched int    `json:"dispatched"`
	Failed     int    `json:"failed"`
}

type FileStore struct {
	path      string
	mu        sync.Mutex
	schedules map[string]Schedule
	runs      map[string]ScheduleRun
	runKeys   map[string]string
}

type persistedState struct {
	Schedules map[string]Schedule    `json:"schedules"`
	Runs      map[string]ScheduleRun `json:"runs"`
}

func OpenFileStore(path string) (*FileStore, error) {
	store := &FileStore{
		path:      path,
		schedules: map[string]Schedule{},
		runs:      map[string]ScheduleRun{},
		runKeys:   map[string]string{},
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return store, nil
	}
	var state persistedState
	if err := json.Unmarshal(body, &state); err != nil {
		return nil, err
	}
	if state.Schedules != nil {
		store.schedules = state.Schedules
	}
	if state.Runs != nil {
		store.runs = state.Runs
	}
	store.rebuildRunKeys()
	return store, nil
}

func (s *FileStore) CreateSchedule(input ScheduleInput, now time.Time) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule, err := NewSchedule(input, now)
	if err != nil {
		return Schedule{}, err
	}
	if s.externalIDExists(schedule.Namespace, schedule.ExternalID, "") {
		return Schedule{}, ErrConflict
	}
	s.schedules[schedule.ID] = schedule
	return schedule, s.saveLocked()
}

func (s *FileStore) UpdateSchedule(id string, input ScheduleInput, now time.Time) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule, ok := s.schedules[id]
	if !ok {
		return Schedule{}, ErrNotFound
	}
	if err := schedule.Apply(input, now); err != nil {
		return Schedule{}, err
	}
	if s.externalIDExists(schedule.Namespace, schedule.ExternalID, id) {
		return Schedule{}, ErrConflict
	}
	s.schedules[id] = schedule
	return schedule, s.saveLocked()
}

func (s *FileStore) GetSchedule(id string) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule, ok := s.schedules[id]
	if !ok {
		return Schedule{}, ErrNotFound
	}
	return schedule, nil
}

func (s *FileStore) ListSchedules() []Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]Schedule, 0, len(s.schedules))
	for _, schedule := range s.schedules {
		items = append(items, schedule)
	}
	sort.Slice(items, func(i, j int) bool {
		left, right := items[i], items[j]
		if left.NextRunAt == nil {
			return false
		}
		if right.NextRunAt == nil {
			return true
		}
		return left.NextRunAt.Before(*right.NextRunAt)
	})
	return items
}

func (s *FileStore) DeleteSchedule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.schedules[id]; !ok {
		return ErrNotFound
	}
	delete(s.schedules, id)
	return s.saveLocked()
}

func (s *FileStore) SetScheduleEnabled(id string, enabled bool, now time.Time) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule, ok := s.schedules[id]
	if !ok {
		return Schedule{}, ErrNotFound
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
	s.schedules[id] = schedule
	return schedule, s.saveLocked()
}

func (s *FileStore) ClaimDueRuns(now time.Time, limit int) ([]ScheduleRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit < 1 {
		limit = 100
	}
	claimed := make([]ScheduleRun, 0, limit)
	for _, schedule := range s.schedules {
		if len(claimed) >= limit {
			break
		}
		if !schedule.Enabled || schedule.NextRunAt == nil || schedule.NextRunAt.After(now) {
			continue
		}
		scheduledAt := schedule.NextRunAt.UTC()
		key := runKey(schedule.ID, scheduledAt)
		if _, exists := s.runKeys[key]; !exists {
			run := newRun(schedule, scheduledAt, now)
			s.runs[run.ID] = run
			s.runKeys[key] = run.ID
			claimed = append(claimed, run)
			schedule.LastRunAt = &scheduledAt
			schedule.LastStatus = RunPending
		}
		schedule.NextRunAt = schedule.ComputeFollowingRun(scheduledAt)
		schedule.UpdatedAt = now.UTC()
		s.schedules[schedule.ID] = schedule
	}
	if len(claimed) == 0 {
		return claimed, nil
	}
	return claimed, s.saveLocked()
}

func (s *FileStore) ClaimRunnableRuns(now time.Time, workerID string, limit int) ([]ScheduleRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit < 1 {
		limit = 100
	}
	items := make([]ScheduleRun, 0)
	for _, run := range s.runs {
		isPending := run.Status == RunPending && (run.NextAttemptAt == nil || !run.NextAttemptAt.After(now))
		isStale := run.Status == RunDispatching && run.LockedAt != nil && !run.LockedAt.After(now.Add(-RunLockTimeout))
		if !isPending && !isStale {
			continue
		}
		items = append(items, run)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].ScheduledAt.Before(items[j].ScheduledAt)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	for index := range items {
		run := items[index]
		wasPending := run.Status == RunPending
		run.Status = RunDispatching
		if wasPending {
			run.AttemptCount++
		}
		run.LockedBy = workerID
		lockedAt := now.UTC()
		run.LockedAt = &lockedAt
		run.UpdatedAt = lockedAt
		s.runs[run.ID] = run
		items[index] = run
	}
	if len(items) == 0 {
		return items, nil
	}
	return items, s.saveLocked()
}

func (s *FileStore) CompleteRun(runID string, statusCode int, body string, errMessage string, now time.Time) (ScheduleRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[runID]
	if !ok {
		return ScheduleRun{}, ErrNotFound
	}
	schedule := s.schedules[run.ScheduleID]
	run.CallbackResponseBody = truncate(body, 4096)
	run.ErrorMessage = truncate(errMessage, 2048)
	if statusCode > 0 {
		run.CallbackStatusCode = &statusCode
	}
	run.UpdatedAt = now.UTC()
	if errMessage == "" && statusCode >= 200 && statusCode < 300 {
		run.Status = RunDispatched
		dispatchedAt := now.UTC()
		run.DispatchedAt = &dispatchedAt
		run.NextAttemptAt = nil
		schedule.LastStatus = RunDispatched
	} else if run.AttemptCount < run.MaxAttempts {
		run.Status = RunPending
		next := now.Add(backoffForAttempt(schedule.Retry, run.AttemptCount)).UTC()
		run.NextAttemptAt = &next
		schedule.LastStatus = RunPending
	} else {
		run.Status = RunFailed
		run.NextAttemptAt = nil
		schedule.LastStatus = RunFailed
	}
	s.runs[run.ID] = run
	if schedule.ID != "" {
		s.schedules[schedule.ID] = schedule
	}
	return run, s.saveLocked()
}

func (s *FileStore) TriggerRun(scheduleID string, scheduledAt time.Time, now time.Time) (ScheduleRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule, ok := s.schedules[scheduleID]
	if !ok {
		return ScheduleRun{}, ErrNotFound
	}
	key := runKey(schedule.ID, scheduledAt.UTC())
	if existingID, exists := s.runKeys[key]; exists {
		return s.runs[existingID], nil
	}
	run := newRun(schedule, scheduledAt.UTC(), now)
	s.runs[run.ID] = run
	s.runKeys[key] = run.ID
	schedule.LastRunAt = &run.ScheduledAt
	schedule.LastStatus = RunPending
	s.schedules[schedule.ID] = schedule
	return run, s.saveLocked()
}

func (s *FileStore) GetRun(id string) (ScheduleRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[id]
	if !ok {
		return ScheduleRun{}, ErrNotFound
	}
	return run, nil
}

func (s *FileStore) ListRuns(filter RunFilter) []ScheduleRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]ScheduleRun, 0, len(s.runs))
	for _, run := range s.runs {
		if filter.ScheduleID != "" && run.ScheduleID != filter.ScheduleID {
			continue
		}
		items = append(items, run)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].ScheduledAt.After(items[j].ScheduledAt)
	})
	limit := filter.Limit
	if limit < 1 {
		limit = 100
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

func (s *FileStore) Overview(now time.Time) Overview {
	s.mu.Lock()
	defer s.mu.Unlock()
	overview := Overview{
		StatusDistribution: map[string]int{
			RunPending:     0,
			RunDispatching: 0,
			RunDispatched:  0,
			RunFailed:      0,
		},
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	overview.TotalSchedules = len(s.schedules)
	for _, schedule := range s.schedules {
		if schedule.Enabled {
			overview.ActiveSchedules++
		}
		if schedule.NextRunAt != nil && (overview.NextRunAt == nil || schedule.NextRunAt.Before(*overview.NextRunAt)) {
			next := schedule.NextRunAt.UTC()
			overview.NextRunAt = &next
		}
		overview.UpcomingSchedules = append(overview.UpcomingSchedules, schedule)
	}
	sort.Slice(overview.UpcomingSchedules, func(i, j int) bool {
		left, right := overview.UpcomingSchedules[i], overview.UpcomingSchedules[j]
		if left.NextRunAt == nil {
			return false
		}
		if right.NextRunAt == nil {
			return true
		}
		return left.NextRunAt.Before(*right.NextRunAt)
	})
	if len(overview.UpcomingSchedules) > 5 {
		overview.UpcomingSchedules = overview.UpcomingSchedules[:5]
	}
	runs := make([]ScheduleRun, 0, len(s.runs))
	for _, run := range s.runs {
		runs = append(runs, run)
		overview.StatusDistribution[run.Status]++
		if run.Status == RunPending || run.Status == RunDispatching {
			overview.PendingRuns++
		}
		if !run.CreatedAt.Before(today) {
			if run.Status == RunDispatched {
				overview.DispatchedToday++
			}
			if run.Status == RunFailed {
				overview.FailedToday++
			}
		}
	}
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].CreatedAt.After(runs[j].CreatedAt)
	})
	overview.RecentRuns = runs
	if len(overview.RecentRuns) > 8 {
		overview.RecentRuns = overview.RecentRuns[:8]
	}
	overview.RunsByDay = buildRunsByDay(runs, now.UTC())
	return overview
}

func (s *FileStore) externalIDExists(namespace string, externalID string, exceptID string) bool {
	for _, schedule := range s.schedules {
		if schedule.ID == exceptID {
			continue
		}
		if schedule.Namespace == namespace && schedule.ExternalID == externalID {
			return true
		}
	}
	return false
}

func (s *FileStore) saveLocked() error {
	state := persistedState{
		Schedules: s.schedules,
		Runs:      s.runs,
	}
	body, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := s.path + ".tmp"
	if err := os.WriteFile(tmpPath, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, s.path)
}

func (s *FileStore) rebuildRunKeys() {
	s.runKeys = map[string]string{}
	for _, run := range s.runs {
		s.runKeys[runKey(run.ScheduleID, run.ScheduledAt)] = run.ID
	}
}

func runKey(scheduleID string, scheduledAt time.Time) string {
	return scheduleID + "|" + scheduledAt.UTC().Format(time.RFC3339)
}

func buildRunsByDay(runs []ScheduleRun, now time.Time) []RunsByDay {
	byDay := map[string]*RunsByDay{}
	for i := 13; i >= 0; i-- {
		day := now.AddDate(0, 0, -i)
		key := day.Format("2006-01-02")
		byDay[key] = &RunsByDay{Date: key}
	}
	for _, run := range runs {
		key := run.CreatedAt.UTC().Format("2006-01-02")
		day, ok := byDay[key]
		if !ok {
			continue
		}
		day.Total++
		if run.Status == RunDispatched {
			day.Dispatched++
		}
		if run.Status == RunFailed {
			day.Failed++
		}
	}
	result := make([]RunsByDay, 0, len(byDay))
	for _, day := range byDay {
		result = append(result, *day)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Date < result[j].Date
	})
	return result
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}
