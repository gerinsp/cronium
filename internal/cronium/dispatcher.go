package cronium

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

type Dispatcher struct {
	client        *http.Client
	store         Store
	logger        *slog.Logger
	signingSecret []byte
}

func NewDispatcher(client *http.Client, store Store, logger *slog.Logger) *Dispatcher {
	return NewDispatcherWithSigningSecret(client, store, logger, "")
}

func NewDispatcherWithSigningSecret(client *http.Client, store Store, logger *slog.Logger, signingSecret string) *Dispatcher {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &Dispatcher{client: client, store: store, logger: logger, signingSecret: []byte(signingSecret)}
}

func (d *Dispatcher) Dispatch(run ScheduleRun) {
	now := time.Now().UTC()
	schedule, err := d.store.GetSchedule(run.ScheduleID)
	if err != nil {
		_, _ = d.store.CompleteRun(run.ID, 0, "", "schedule not found", now)
		return
	}
	event := DispatchEvent{
		Event:          "schedule.due",
		RunID:          run.ID,
		ScheduleID:     run.ScheduleID,
		Namespace:      run.Namespace,
		ExternalID:     run.ExternalID,
		ScheduledAt:    run.ScheduledAt,
		IdempotencyKey: run.IdempotencyKey,
		Payload:        run.Payload,
	}
	body, err := json.Marshal(event)
	if err != nil {
		_, _ = d.store.CompleteRun(run.ID, 0, "", err.Error(), time.Now().UTC())
		return
	}
	request, err := http.NewRequest(schedule.Callback.Method, schedule.Callback.URL, bytes.NewReader(body))
	if err != nil {
		_, _ = d.store.CompleteRun(run.ID, 0, "", err.Error(), time.Now().UTC())
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Cronium/0.1")
	request.Header.Set("X-Cronium-Event", "schedule.due")
	request.Header.Set("X-Cronium-Run-ID", run.ID)
	request.Header.Set("Idempotency-Key", run.IdempotencyKey)
	for key, value := range schedule.Callback.Headers {
		request.Header.Set(key, value)
	}
	if len(d.signingSecret) > 0 {
		timestamp := strconv.FormatInt(time.Now().UTC().Unix(), 10)
		mac := hmac.New(sha256.New, d.signingSecret)
		_, _ = mac.Write([]byte(timestamp))
		_, _ = mac.Write([]byte("."))
		_, _ = mac.Write(body)
		request.Header.Set("X-Cronium-Timestamp", timestamp)
		request.Header.Set("X-Cronium-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
	}
	response, err := d.client.Do(request)
	if err != nil {
		d.logger.Warn("callback dispatch failed", "run_id", run.ID, "error", err)
		_, _ = d.store.CompleteRun(run.ID, 0, "", err.Error(), time.Now().UTC())
		return
	}
	defer response.Body.Close()
	responseBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	errMessage := ""
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		errMessage = response.Status
	}
	updated, err := d.store.CompleteRun(run.ID, response.StatusCode, string(responseBody), errMessage, time.Now().UTC())
	if err != nil {
		d.logger.Warn("complete run failed", "run_id", run.ID, "error", err)
		return
	}
	d.logger.Info("callback dispatched", "run_id", run.ID, "status", updated.Status, "status_code", response.StatusCode)
}
