package cronium

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServerAuthenticationAndHealth(t *testing.T) {
	handler := newTestServer(t, ServerOptions{
		APIKey:              "test-api-key",
		DashboardEnabled:    false,
		MaxRequestBodyBytes: 1024,
	})

	health := performRequest(handler, http.MethodGet, "/health", "", nil)
	if health.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d", health.Code, http.StatusOK)
	}

	unauthorized := performRequest(handler, http.MethodGet, "/v1/schedules", "", nil)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}
	assertErrorCode(t, unauthorized, "unauthorized")

	authorized := performRequest(handler, http.MethodGet, "/v1/schedules", "", map[string]string{
		"Authorization": "Bearer test-api-key",
	})
	if authorized.Code != http.StatusOK {
		t.Fatalf("authorized status = %d, want %d: %s", authorized.Code, http.StatusOK, authorized.Body.String())
	}
	if authorized.Header().Get("X-Request-ID") == "" {
		t.Fatal("authorized response is missing X-Request-ID")
	}
	if authorized.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("security headers were not applied")
	}
}

func TestServerDashboardBasicAuth(t *testing.T) {
	handler := newTestServer(t, ServerOptions{
		DashboardUsername:   "operator",
		DashboardPassword:   "dashboard-password",
		DashboardEnabled:    true,
		MaxRequestBodyBytes: 1024,
	})

	unauthorized := performRequest(handler, http.MethodGet, "/", "", nil)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("dashboard unauthorized status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.SetBasicAuth("operator", "dashboard-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "<title>Cronium</title>") {
		t.Fatal("dashboard response did not contain the application shell")
	}
	if !strings.Contains(response.Body.String(), `id="build-version"`) {
		t.Fatal("dashboard response did not contain build information")
	}
}

func TestDashboardConfigIncludesBuildInformation(t *testing.T) {
	handler := newTestServer(t, ServerOptions{
		DashboardEnabled:    true,
		MaxRequestBodyBytes: 1024,
		Version:             "v0.1.1",
		Commit:              "0123456789abcdef",
	})

	response := performRequest(handler, http.MethodGet, "/config.js", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("config status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	body := response.Body.String()
	if !strings.Contains(body, `"version":"v0.1.1"`) {
		t.Fatalf("config is missing version: %s", body)
	}
	if !strings.Contains(body, `"commit":"0123456789abcdef"`) {
		t.Fatalf("config is missing commit: %s", body)
	}
}

func TestServerCORSAllowlist(t *testing.T) {
	handler := newTestServer(t, ServerOptions{
		APIKey:              "test-api-key",
		AllowedOrigins:      []string{"https://app.example.com"},
		DashboardEnabled:    false,
		MaxRequestBodyBytes: 1024,
	})

	allowed := performRequest(handler, http.MethodOptions, "/v1/schedules", "", map[string]string{
		"Origin":                        "https://app.example.com",
		"Access-Control-Request-Method": http.MethodPost,
	})
	if allowed.Code != http.StatusNoContent {
		t.Fatalf("allowed preflight status = %d, want %d", allowed.Code, http.StatusNoContent)
	}
	if allowed.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatal("allowed preflight is missing Access-Control-Allow-Origin")
	}

	forbidden := performRequest(handler, http.MethodOptions, "/v1/schedules", "", map[string]string{
		"Origin": "https://attacker.example",
	})
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("forbidden preflight status = %d, want %d", forbidden.Code, http.StatusForbidden)
	}
	assertErrorCode(t, forbidden, "origin_not_allowed")
}

func TestServerAllowsSameOriginRequestsWithoutCORSAllowlist(t *testing.T) {
	handler := newTestServer(t, DefaultServerOptions())
	response := performRequest(handler, http.MethodPost, "/v1/schedules", `{}`, map[string]string{
		"Origin":       "http://example.com",
		"Content-Type": "application/json",
		"Host":         "example.com",
	})
	if response.Code != http.StatusBadRequest {
		t.Fatalf("same-origin status = %d, want %d: %s", response.Code, http.StatusBadRequest, response.Body.String())
	}
	if response.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("same-origin response should not include CORS headers")
	}
}

func TestServerRejectsOversizedAndTrailingJSON(t *testing.T) {
	handler := newTestServer(t, ServerOptions{
		APIKey:              "test-api-key",
		DashboardEnabled:    false,
		MaxRequestBodyBytes: 16,
	})
	headers := map[string]string{
		"Authorization": "Bearer test-api-key",
		"Content-Type":  "application/json",
	}

	oversized := performRequest(handler, http.MethodPost, "/v1/schedules", `{"payload":"this is too large"}`, headers)
	if oversized.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want %d: %s", oversized.Code, http.StatusRequestEntityTooLarge, oversized.Body.String())
	}
	assertErrorCode(t, oversized, "payload_too_large")

	trailingHandler := newTestServer(t, ServerOptions{
		APIKey:              "test-api-key",
		DashboardEnabled:    false,
		MaxRequestBodyBytes: 1024,
	})
	trailing := performRequest(trailingHandler, http.MethodPost, "/v1/schedules", `{} {}`, headers)
	if trailing.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d, want %d", trailing.Code, http.StatusBadRequest)
	}
	assertErrorCode(t, trailing, "invalid_request")
}

func TestServerRejectsInvalidRunLimit(t *testing.T) {
	handler := newTestServer(t, DefaultServerOptions())
	response := performRequest(handler, http.MethodGet, "/v1/runs?limit=1001", "", nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	assertErrorCode(t, response, "invalid_query")
}

func TestFileStoreReclaimsStaleDispatch(t *testing.T) {
	store, err := OpenFileStore(t.TempDir() + "/store.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 9, 10, 0, 0, 0, time.UTC)
	schedule, err := store.CreateSchedule(ScheduleInput{
		Namespace:  "test",
		ExternalID: "stale-run",
		Name:       "Stale run recovery",
		Schedule: ScheduleSpec{
			Type:         ScheduleTypeInterval,
			EverySeconds: 60,
			Timezone:     "UTC",
		},
		Callback: CallbackSpec{URL: "https://app.example.com/callback", Method: http.MethodPost},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.TriggerRun(schedule.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}

	firstClaim, err := store.ClaimRunnableRuns(now, "worker-a", 10)
	if err != nil || len(firstClaim) != 1 {
		t.Fatalf("first claim = %d runs, error %v", len(firstClaim), err)
	}
	if firstClaim[0].AttemptCount != 1 {
		t.Fatalf("first attempt count = %d, want 1", firstClaim[0].AttemptCount)
	}

	earlyClaim, err := store.ClaimRunnableRuns(now.Add(RunLockTimeout-time.Second), "worker-b", 10)
	if err != nil || len(earlyClaim) != 0 {
		t.Fatalf("early reclaim = %d runs, error %v", len(earlyClaim), err)
	}

	staleClaim, err := store.ClaimRunnableRuns(now.Add(RunLockTimeout), "worker-b", 10)
	if err != nil || len(staleClaim) != 1 {
		t.Fatalf("stale reclaim = %d runs, error %v", len(staleClaim), err)
	}
	if staleClaim[0].ID != run.ID || staleClaim[0].AttemptCount != 1 {
		t.Fatalf("stale run = %#v, want run %s with attempt count 1", staleClaim[0], run.ID)
	}
}

func TestUnchangedScheduleUpdatePreservesDueRun(t *testing.T) {
	store, err := OpenFileStore(t.TempDir() + "/store.json")
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 7, 22, 13, 50, 0, 0, time.FixedZone("WIB", 7*60*60))
	dueAt := time.Date(2026, 7, 22, 13, 55, 0, 0, createdAt.Location())
	input := ScheduleInput{
		Namespace:  "data-platform",
		ExternalID: "job-definition-14",
		Name:       "fetch_ga4_data",
		Schedule: ScheduleSpec{
			Type:       ScheduleTypeCron,
			Expression: "55 13 * * *",
			Timezone:   "Asia/Jakarta",
		},
		Callback: CallbackSpec{URL: "https://app.example.com/callback", Method: http.MethodPost},
	}
	schedule, err := store.CreateSchedule(input, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	if schedule.NextRunAt == nil || !schedule.NextRunAt.Equal(dueAt) {
		t.Fatalf("initial next run = %v, want %v", schedule.NextRunAt, dueAt)
	}

	updated, err := store.UpdateSchedule(schedule.ID, input, dueAt.Add(400*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(dueAt) {
		t.Fatalf("next run after unchanged update = %v, want preserved due time %v", updated.NextRunAt, dueAt)
	}

	runs, err := store.ClaimDueRuns(dueAt.Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || !runs[0].ScheduledAt.Equal(dueAt) {
		t.Fatalf("claimed runs = %#v, want one run scheduled at %v", runs, dueAt)
	}
}

func TestScheduleTimingChangeRecomputesNextRun(t *testing.T) {
	store, err := OpenFileStore(t.TempDir() + "/store.json")
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Date(2026, 7, 22, 13, 50, 0, 0, time.FixedZone("WIB", 7*60*60))
	input := ScheduleInput{
		ExternalID: "changing-schedule",
		Schedule: ScheduleSpec{
			Type:       ScheduleTypeCron,
			Expression: "55 13 * * *",
			Timezone:   "Asia/Jakarta",
		},
		Callback: CallbackSpec{URL: "https://app.example.com/callback", Method: http.MethodPost},
	}
	schedule, err := store.CreateSchedule(input, createdAt)
	if err != nil {
		t.Fatal(err)
	}

	input.Schedule.Expression = "0 14 * * *"
	updated, err := store.UpdateSchedule(schedule.ID, input, createdAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 7, 22, 14, 0, 0, 0, createdAt.Location())
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(want) {
		t.Fatalf("next run after timing change = %v, want %v", updated.NextRunAt, want)
	}
}

func TestDispatcherSignsCallback(t *testing.T) {
	type callbackRequest struct {
		body      []byte
		timestamp string
		signature string
		accept    string
	}
	received := make(chan callbackRequest, 1)
	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		received <- callbackRequest{
			body:      body,
			timestamp: r.Header.Get("X-Cronium-Timestamp"),
			signature: r.Header.Get("X-Cronium-Signature"),
			accept:    r.Header.Get("Accept"),
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer callbackServer.Close()

	store, err := OpenFileStore(t.TempDir() + "/store.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	schedule, err := store.CreateSchedule(ScheduleInput{
		Namespace:  "test",
		ExternalID: "signed-callback",
		Name:       "Signed callback",
		Schedule: ScheduleSpec{
			Type:         ScheduleTypeInterval,
			EverySeconds: 60,
			Timezone:     "UTC",
		},
		Callback: CallbackSpec{URL: callbackServer.URL, Method: http.MethodPost},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.TriggerRun(schedule.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := store.ClaimRunnableRuns(now, "worker-a", 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("claim run: count %d, error %v", len(runs), err)
	}

	secret := strings.Repeat("s", 32)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dispatcher := NewDispatcherWithSigningSecret(callbackServer.Client(), store, logger, secret)
	dispatcher.Dispatch(runs[0])
	request := <-received

	if request.timestamp == "" || request.signature == "" {
		t.Fatal("callback signature headers are missing")
	}
	if request.accept != "application/json" {
		t.Fatalf("Accept header = %q, want application/json", request.accept)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(request.timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(request.body)
	expected := "v1=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(request.signature), []byte(expected)) {
		t.Fatalf("signature = %q, want %q", request.signature, expected)
	}
}

func newTestServer(t *testing.T, options ServerOptions) http.Handler {
	t.Helper()
	store, err := OpenFileStore(t.TempDir() + "/store.json")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewServerWithOptions(store, nil, logger, options).Routes()
}

func performRequest(handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	for key, value := range headers {
		if strings.EqualFold(key, "Host") {
			request.Host = value
		} else {
			request.Header.Set(key, value)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, expected string) {
	t.Helper()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if payload.Error.Code != expected {
		t.Fatalf("error code = %q, want %q", payload.Error.Code, expected)
	}
}
