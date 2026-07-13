package cronium

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

type Scheduler struct {
	store      Store
	dispatcher *Dispatcher
	logger     *slog.Logger
	workerID   string
	tickEvery  time.Duration
	sem        chan struct{}
	wg         sync.WaitGroup
}

func NewScheduler(store Store, dispatcher *Dispatcher, logger *slog.Logger, workerID string, tickEvery time.Duration) *Scheduler {
	if tickEvery <= 0 {
		tickEvery = time.Second
	}
	return &Scheduler{
		store:      store,
		dispatcher: dispatcher,
		logger:     logger,
		workerID:   workerID,
		tickEvery:  tickEvery,
		sem:        make(chan struct{}, 16),
	}
}

func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(s.tickEvery)
	defer ticker.Stop()
	s.tick()
	for {
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *Scheduler) TickNow() {
	s.tick()
}

func (s *Scheduler) tick() {
	now := time.Now().UTC()
	dueRuns, err := s.store.ClaimDueRuns(now, 250)
	if err != nil {
		s.logger.Warn("claim due runs failed", "error", err)
		return
	}
	if len(dueRuns) > 0 {
		s.logger.Info("claimed due runs", "count", len(dueRuns))
	}
	runnable, err := s.store.ClaimRunnableRuns(now, s.workerID, 250)
	if err != nil {
		s.logger.Warn("claim runnable runs failed", "error", err)
		return
	}
	for _, run := range runnable {
		s.dispatch(run)
	}
}

func (s *Scheduler) dispatch(run ScheduleRun) {
	s.sem <- struct{}{}
	s.wg.Add(1)
	go func() {
		defer func() {
			<-s.sem
			s.wg.Done()
		}()
		s.dispatcher.Dispatch(run)
	}()
}
