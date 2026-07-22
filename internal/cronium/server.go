package cronium

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Server struct {
	store     Store
	scheduler *Scheduler
	logger    *slog.Logger
	options   ServerOptions
}

func NewServer(store Store, scheduler *Scheduler, logger *slog.Logger) *Server {
	return NewServerWithOptions(store, scheduler, logger, DefaultServerOptions())
}

func NewServerWithOptions(store Store, scheduler *Scheduler, logger *slog.Logger, options ServerOptions) *Server {
	if options.MaxRequestBodyBytes <= 0 {
		options.MaxRequestBodyBytes = 1 << 20
	}
	if strings.TrimSpace(options.Version) == "" {
		options.Version = "dev"
	}
	if strings.TrimSpace(options.Commit) == "" {
		options.Commit = "unknown"
	}
	return &Server{store: store, scheduler: scheduler, logger: logger, options: options}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /ready", s.ready)
	mux.HandleFunc("GET /v1/overview", s.overview)
	mux.HandleFunc("GET /v1/schedules", s.listSchedules)
	mux.HandleFunc("POST /v1/schedules", s.createSchedule)
	mux.HandleFunc("GET /v1/runs", s.listRuns)
	mux.HandleFunc("POST /v1/tick", s.tickNow)
	mux.HandleFunc("/", s.root)
	var handler http.Handler = mux
	handler = withAuth(handler, s.options)
	handler = withBodyLimit(handler, s.options.MaxRequestBodyBytes)
	handler = withSecurityHeaders(handler, s.options)
	handler = withCORS(handler, s.options.AllowedOrigins)
	handler = withRecovery(handler, s.logger)
	handler = withAccessLog(handler, s.logger)
	handler = withRequestID(handler)
	return handler
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	if strings.HasPrefix(path, "v1/") {
		s.routeAPI(w, r)
		return
	}
	if !s.options.DashboardEnabled {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if path == "config.js" {
		s.dashboardConfig(w)
		return
	}
	if path == "" {
		path = "index.html"
	}
	if path != "index.html" && strings.Contains(path, "..") {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	staticFS, err := fs.Sub(dashboardFiles, "web")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if path == "index.html" {
		w.Header().Set("Cache-Control", "no-cache")
		r.URL.Path = "/"
	} else {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		r.URL.Path = "/" + path
	}
	http.FileServer(http.FS(staticFS)).ServeHTTP(w, r)
}

func (s *Server) routeAPI(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	switch parts[1] {
	case "schedules":
		s.routeSchedule(w, r, parts[2:])
	case "runs":
		s.routeRun(w, r, parts[2:])
	default:
		writeError(w, http.StatusNotFound, "not_found", "not found")
	}
}

func (s *Server) routeSchedule(w http.ResponseWriter, r *http.Request, parts []string) {
	id := parts[0]
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			s.getSchedule(w, r, id)
		case http.MethodPut:
			s.updateSchedule(w, r, id)
		case http.MethodDelete:
			s.deleteSchedule(w, r, id)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		}
		return
	}
	if len(parts) == 2 {
		switch parts[1] {
		case "pause":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.setScheduleEnabled(w, r, id, false)
		case "resume":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.setScheduleEnabled(w, r, id, true)
		case "trigger":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.triggerSchedule(w, r, id)
		case "runs":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.listRunsForSchedule(w, r, id)
		default:
			writeError(w, http.StatusNotFound, "not_found", "not found")
		}
		return
	}
	writeError(w, http.StatusNotFound, "not_found", "not found")
}

func (s *Server) routeRun(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) != 1 || r.Method != http.MethodGet {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	run, err := s.store.GetRun(parts[0])
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "cronium"})
}

type readyStore interface {
	Ping(context.Context) error
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if store, ok := s.store.(readyStore); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := store.Ping(ctx); err != nil {
			s.logger.Warn("readiness check failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "not_ready", "database is not ready")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready", "service": "cronium"})
}

func (s *Server) dashboardConfig(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	config := map[string]string{
		"apiBaseURL": strings.TrimSuffix(s.options.PublicAPIBaseURL, "/"),
		"version":    s.options.Version,
		"commit":     s.options.Commit,
	}
	encoded, _ := json.Marshal(config)
	_, _ = w.Write([]byte("window.CRONIUM_CONFIG=" + string(encoded) + ";\n"))
}

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Overview(time.Now().UTC()))
}

func (s *Server) listSchedules(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"schedules": s.store.ListSchedules()})
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var input ScheduleInput
	if err := decodeJSON(r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	schedule, err := s.store.CreateSchedule(input, time.Now().UTC())
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, schedule)
}

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request, id string) {
	schedule, err := s.store.GetSchedule(id)
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request, id string) {
	var input ScheduleInput
	if err := decodeJSON(r, &input); err != nil {
		writeDecodeError(w, err)
		return
	}
	schedule, err := s.store.UpdateSchedule(id, input, time.Now().UTC())
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request, id string) {
	if err := s.store.DeleteSchedule(id); err != nil {
		s.statusFromError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setScheduleEnabled(w http.ResponseWriter, r *http.Request, id string, enabled bool) {
	schedule, err := s.store.SetScheduleEnabled(id, enabled, time.Now().UTC())
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) triggerSchedule(w http.ResponseWriter, r *http.Request, id string) {
	type request struct {
		ScheduledAt *time.Time `json:"scheduled_at"`
	}
	var input request
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &input); err != nil {
			writeDecodeError(w, err)
			return
		}
	}
	scheduledAt := time.Now().UTC()
	if input.ScheduledAt != nil {
		scheduledAt = input.ScheduledAt.UTC()
	}
	run, err := s.store.TriggerRun(id, scheduledAt, time.Now().UTC())
	if err != nil {
		s.statusFromError(w, r, err)
		return
	}
	if s.scheduler != nil {
		s.scheduler.TickNow()
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, err := queryLimit(r, 100)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_query", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": s.store.ListRuns(RunFilter{Limit: limit})})
}

func (s *Server) listRunsForSchedule(w http.ResponseWriter, r *http.Request, id string) {
	limit, err := queryLimit(r, 100)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_query", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": s.store.ListRuns(RunFilter{ScheduleID: id, Limit: limit})})
}

func (s *Server) tickNow(w http.ResponseWriter, _ *http.Request) {
	if s.scheduler != nil {
		s.scheduler.TickNow()
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

func decodeJSON(r *http.Request, target any) error {
	contentType := strings.TrimSpace(r.Header.Get("Content-Type"))
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			return errors.New("Content-Type must be application/json")
		}
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return errors.New("request body must contain a single JSON object")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body is too large")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, detail string) {
	writeAPIError(w, status, code, detail)
}

func writeAPIError(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]any{
		"detail": detail,
		"error": map[string]string{
			"code":       code,
			"message":    detail,
			"request_id": w.Header().Get("X-Request-ID"),
		},
	})
}

func (s *Server) statusFromError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "namespace and external_id already exist")
	case errors.Is(err, ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		s.logger.Error("api request failed", "request_id", requestIDFromContext(r.Context()), "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

func queryLimit(r *http.Request, fallback int) (int, error) {
	value := r.URL.Query().Get("limit")
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 || parsed > 1000 {
		return 0, errors.New("limit must be an integer between 1 and 1000")
	}
	return parsed, nil
}
