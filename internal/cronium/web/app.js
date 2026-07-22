const state = {
  schedules: [],
  runs: [],
  overview: null,
  selectedScheduleId: null,
  editingScheduleId: null,
  chartMode: "total",
  eventMode: "total",
  activeView: null,
};

const runtimeConfig = window.CRONIUM_CONFIG || {};
const apiBaseURL = String(runtimeConfig.apiBaseURL || "").replace(/\/+$/, "");
const buildVersion = String(runtimeConfig.version || "dev");
const buildCommit = String(runtimeConfig.commit || "unknown");

document.getElementById("build-version").textContent = buildVersion;
document.getElementById("build-version").title = buildVersion;
document.getElementById("build-commit").textContent = buildCommit === "unknown" ? buildCommit : buildCommit.slice(0, 12);
document.getElementById("build-commit").title = buildCommit;

const els = {
  selectedTitle: document.getElementById("selected-title"),
  titleSubtitle: document.getElementById("title-subtitle"),
  status: document.getElementById("stat-status"),
  statusNote: document.getElementById("stat-status-note"),
  success: document.getElementById("stat-success"),
  performance: document.getElementById("stat-performance"),
  executions: document.getElementById("stat-executions"),
  alerts: document.getElementById("stat-alerts"),
  scheduleTable: document.getElementById("schedule-table"),
  scheduleCount: document.getElementById("schedule-count"),
  runList: document.getElementById("run-list"),
  detailRunList: document.getElementById("detail-run-list"),
  eventBars: document.getElementById("event-bars"),
  namespaceFilter: document.getElementById("namespace-filter"),
  searchInput: document.getElementById("search-input"),
  chart: document.getElementById("runs-chart"),
  chartMode: document.getElementById("chart-mode"),
  eventMode: document.getElementById("event-mode"),
  eventSummary: document.getElementById("event-summary"),
  detailKey: document.getElementById("detail-key"),
  detailType: document.getElementById("detail-type"),
  detailTypeBadge: document.getElementById("detail-type-badge"),
  detailRunNote: document.getElementById("detail-run-note"),
  detailNamespace: document.getElementById("detail-namespace"),
  detailTimezone: document.getElementById("detail-timezone"),
  detailCallback: document.getElementById("detail-callback"),
  callbackMethodLabel: document.getElementById("callback-method-label"),
  callbackTargetLabel: document.getElementById("callback-target-label"),
  detailRetry: document.getElementById("detail-retry"),
  detailStatus: document.getElementById("detail-status"),
  triggerButton: document.getElementById("trigger-button"),
  editButton: document.getElementById("edit-schedule-button"),
  deleteButton: document.getElementById("delete-schedule-button"),
  toggleButton: document.getElementById("toggle-button"),
  dialog: document.getElementById("schedule-dialog"),
  dialogTitle: document.getElementById("schedule-dialog-title"),
  submitButton: document.getElementById("schedule-submit-button"),
  form: document.getElementById("schedule-form"),
  scheduleTypeInput: document.querySelector('[name="type"]'),
  scheduleFields: document.querySelectorAll("[data-schedule-field]"),
  navItems: document.querySelectorAll("[data-view]"),
  pageViews: document.querySelectorAll(".page-view"),
  chartLegendItems: document.querySelectorAll("[data-chart-mode]"),
};

async function api(path, options = {}) {
  const response = await fetch(`${apiBaseURL}${path}`, {
    credentials: "include",
    headers: { "Content-Type": "application/json", ...(options.headers || {}) },
    ...options,
  });
  if (!response.ok) {
    const error = await response.json().catch(() => ({ detail: response.statusText }));
    const requestID = error.error?.request_id || response.headers.get("X-Request-ID");
    const detail = error.error?.message || error.detail || response.statusText;
    throw new Error(requestID ? `${detail} (request ${requestID})` : detail);
  }
  if (response.status === 204) return null;
  return response.json();
}

async function refresh() {
  const [overview, schedules, runs] = await Promise.all([
    api("/v1/overview"),
    api("/v1/schedules"),
    api("/v1/runs?limit=50"),
  ]);
  state.overview = overview;
  state.schedules = schedules.schedules || [];
  state.runs = runs.runs || [];
  state.selectedScheduleId = scheduleIDFromHash() || state.selectedScheduleId;
  if (state.selectedScheduleId && !state.schedules.some((item) => item.id === state.selectedScheduleId)) {
    state.selectedScheduleId = null;
  }
  render();
}

function render() {
  renderView();
  renderNamespaceFilter();
  renderOverviewStats();
  renderScheduleHeader();
  renderSchedules();
  renderDetails();
  renderRuns();
  renderDetailRuns();
  renderEvents();
  renderChart();
  renderChartLegend();
}

function selectedSchedule() {
  return state.schedules.find((item) => item.id === state.selectedScheduleId) || null;
}

function scheduleByID(id) {
  return state.schedules.find((item) => item.id === id) || null;
}

function renderOverviewStats() {
  const overview = state.overview || {};
  const totalRuns = Number(overview.status_distribution?.dispatched || 0)
    + Number(overview.status_distribution?.failed || 0)
    + Number(overview.status_distribution?.pending || 0)
    + Number(overview.status_distribution?.dispatching || 0);
  const failed = Number(overview.status_distribution?.failed || 0);
  const successRate = totalRuns === 0 ? 100 : Math.max(0, Math.round(((totalRuns - failed) / totalRuns) * 10000) / 100);
  const hasFailure = failed > 0;
  const activeSchedules = overview.active_schedules || 0;
  els.status.textContent = hasFailure ? "Issues" : activeSchedules > 0 ? "Healthy" : "No schedules";
  els.status.className = hasFailure ? "status-pill failed" : "healthy-pill";
  els.statusNote.textContent = activeSchedules > 0 ? `${activeSchedules} active schedule${activeSchedules === 1 ? "" : "s"}` : "No active schedules";
  els.success.textContent = totalRuns === 0 ? "-" : `${successRate}%`;
  els.performance.textContent = String(overview.pending_runs || 0);
  els.executions.textContent = String(overview.dispatched_today || 0);
  els.alerts.textContent = (overview.failed_today || 0) > 0 ? String(overview.failed_today) : "None";
}

function renderScheduleHeader() {
  const schedule = selectedSchedule();
  els.selectedTitle.textContent = schedule?.name || "Schedule not found";
  els.titleSubtitle.textContent = schedule
    ? `${scheduleRunSentence(schedule)}  •  ${schedule.next_run_at ? `Next ${relativeTime(schedule.next_run_at)}` : "No next run"}`
    : "Return to Schedules and select a schedule.";
}

function renderView() {
  const view = currentView();
  const viewChanged = state.activeView !== view;
  state.activeView = view;
  els.pageViews.forEach((page) => {
    page.classList.toggle("active", page.id === view);
  });
  els.navItems.forEach((item) => {
    const navView = view === "schedule-detail" ? "schedules" : view;
    item.classList.toggle("active", item.dataset.view === navView);
  });
  if (viewChanged) window.scrollTo(0, 0);
}

function renderNamespaceFilter() {
  const current = els.namespaceFilter.value;
  const namespaces = [...new Set(state.schedules.map((item) => item.namespace).filter(Boolean))].sort();
  els.namespaceFilter.innerHTML = `<option value="">All namespaces</option>${namespaces
    .map((namespace) => `<option value="${escapeHtml(namespace)}">${escapeHtml(namespace)}</option>`)
    .join("")}`;
  els.namespaceFilter.value = namespaces.includes(current) ? current : "";
}

function filteredSchedules() {
  const query = els.searchInput.value.trim().toLowerCase();
  const namespace = els.namespaceFilter.value;
  return state.schedules.filter((schedule) => {
    const matchesNamespace = !namespace || schedule.namespace === namespace;
    const haystack = `${schedule.name} ${schedule.external_id} ${schedule.namespace}`.toLowerCase();
    return matchesNamespace && (!query || haystack.includes(query));
  });
}

function renderSchedules() {
  const items = filteredSchedules();
  els.scheduleCount.textContent = `${items.length} schedule${items.length === 1 ? "" : "s"}`;
  if (items.length === 0) {
    els.scheduleTable.innerHTML = `<tr><td colspan="6"><div class="empty-state">No schedules registered.</div></td></tr>`;
    return;
  }
  els.scheduleTable.innerHTML = items.map((schedule) => {
    const status = schedule.enabled ? "active" : "paused";
    return `
      <tr data-schedule-id="${escapeHtml(schedule.id)}">
        <td class="name-cell">
          <strong>${escapeHtml(schedule.name)}</strong>
          <small>${escapeHtml(schedule.external_id || schedule.id)}</small>
        </td>
        <td>${escapeHtml(schedule.namespace)}</td>
        <td>${escapeHtml(scheduleLabel(schedule))}</td>
        <td>${schedule.next_run_at ? formatDateTime(schedule.next_run_at) : "-"}</td>
        <td><span class="status-pill ${status}">${status}</span></td>
        <td><button class="row-select" data-schedule-id="${escapeHtml(schedule.id)}">Details</button></td>
      </tr>
    `;
  }).join("");
  document.querySelectorAll(".row-select").forEach((button) => {
    button.addEventListener("click", () => {
      state.selectedScheduleId = button.dataset.scheduleId;
      window.location.hash = `schedule/${encodeURIComponent(button.dataset.scheduleId)}`;
    });
  });
}

function applyVisibleFilters() {
  renderSchedules();
  renderRuns();
}

function renderDetails() {
  const schedule = selectedSchedule();
  els.triggerButton.disabled = !schedule;
  els.editButton.disabled = !schedule;
  els.deleteButton.disabled = !schedule;
  els.toggleButton.disabled = !schedule;
  if (!schedule) {
    els.detailKey.textContent = "-";
    els.detailType.textContent = "-";
    els.detailTypeBadge.textContent = "CRON";
    els.detailRunNote.textContent = "No schedule selected";
    els.detailNamespace.textContent = "-";
    els.detailTimezone.textContent = "UTC";
    els.detailCallback.textContent = "Callback endpoint will appear here.";
    els.callbackMethodLabel.textContent = "HTTP Callback";
    els.callbackTargetLabel.textContent = "No endpoint configured";
    els.detailRetry.textContent = "None";
    els.detailStatus.textContent = "None";
    els.toggleButton.textContent = "Pause";
    return;
  }
  els.detailKey.textContent = shortKey(schedule.id);
  els.detailTypeBadge.textContent = schedule.schedule?.type?.toUpperCase() || "CRON";
  els.detailType.textContent = scheduleLabel(schedule);
  els.detailRunNote.textContent = scheduleRunSentence(schedule);
  els.detailNamespace.textContent = schedule.namespace || "default";
  els.detailTimezone.textContent = schedule.schedule?.timezone || "UTC";
  const callbackMethod = schedule.callback?.method || "POST";
  const callbackURL = schedule.callback?.url || "-";
  const latestRun = latestRunForSchedule(schedule.id);
  els.detailCallback.textContent = `${callbackMethod} ${callbackURL}`;
  els.callbackMethodLabel.textContent = `${callbackMethod} callback`;
  els.callbackTargetLabel.textContent = compactURL(callbackURL);
  els.detailRetry.textContent = `${schedule.retry?.max_attempts || 1} attempts`;
  if (latestRun) {
    els.detailStatus.innerHTML = `<span class="status-pill ${escapeHtml(latestRun.status)}">${escapeHtml(latestRun.status)}</span><small>${escapeHtml(formatDateTime(latestRun.scheduled_at))}</small>`;
  } else {
    const status = schedule.enabled ? "active" : "paused";
    els.detailStatus.innerHTML = `<span class="status-pill ${status}">${status}</span><small>No dispatch yet</small>`;
  }
  els.toggleButton.textContent = schedule.enabled ? "Pause" : "Resume";
}

function renderRuns() {
  const runs = filteredRuns().slice(0, 50);
  if (runs.length === 0) {
    els.runList.innerHTML = `<div class="empty-state">No callback attempts yet.</div>`;
    return;
  }
  els.runList.innerHTML = runs.map((run) => runCardHTML(run, runTitle(run), true)).join("");
}

function renderDetailRuns() {
  const schedule = selectedSchedule();
  const runs = schedule
    ? state.runs.filter((run) => run.schedule_id === schedule.id).slice(0, 20)
    : [];
  if (runs.length === 0) {
    els.detailRunList.innerHTML = `<div class="empty-state">${schedule ? "No callback attempts for this schedule yet." : "No schedule selected."}</div>`;
    return;
  }
  els.detailRunList.innerHTML = runs.map((run) => runCardHTML(run, formatDateTime(run.scheduled_at), false)).join("");
}

function runCardHTML(run, title, showScheduledAt) {
  const hasFailure = Boolean(run.error_message || run.callback_status_code >= 400);
  const statusCode = Number(run.callback_status_code || 0);
  const failureSummary = statusCode > 0
    ? `HTTP ${statusCode}${run.error_message ? ` · ${run.error_message}` : ""}`
    : run.error_message || "Callback delivery failed";
  const retryNote = run.status === "pending" && run.next_attempt_at
    ? `<div class="run-retry">Next retry ${escapeHtml(formatDateTime(run.next_attempt_at))}</div>`
    : "";
  const failureDetails = hasFailure
    ? `
      <div class="run-failure-summary">
        <strong>Callback failed</strong>
        <span>${escapeHtml(failureSummary)}</span>
      </div>
      ${retryNote}
      <details class="run-failure-details">
        <summary>View failure details</summary>
        <dl>
          <div><dt>Run ID</dt><dd>${escapeHtml(run.id)}</dd></div>
          <div><dt>HTTP status</dt><dd>${statusCode > 0 ? escapeHtml(statusCode) : "No response"}</dd></div>
          <div><dt>Error</dt><dd>${escapeHtml(run.error_message || "No error message returned")}</dd></div>
        </dl>
        ${run.callback_response_body
    ? `<div class="response-label">Response body</div><pre>${escapeHtml(run.callback_response_body)}</pre>`
    : ""}
      </details>
    `
    : "";

  return `
    <article class="run-card">
      <header>
        <strong>${escapeHtml(title)}</strong>
        <span class="status-pill ${escapeHtml(run.status)}">${escapeHtml(run.status)}</span>
      </header>
      <div class="run-meta">${showScheduledAt ? `${escapeHtml(formatDateTime(run.scheduled_at))} · ` : ""}attempt ${run.attempt_count}/${run.max_attempts} · ${escapeHtml(run.namespace || "default")}</div>
      <div class="muted">${escapeHtml(run.idempotency_key)}</div>
      ${failureDetails}
    </article>
  `;
}

function filteredRuns() {
  const query = els.searchInput.value.trim().toLowerCase();
  const namespace = els.namespaceFilter.value;
  return state.runs.filter((run) => {
    const schedule = scheduleByID(run.schedule_id);
    const matchesNamespace = !namespace || run.namespace === namespace || schedule?.namespace === namespace;
    const haystack = [
      run.external_id,
      run.schedule_id,
      run.status,
      run.idempotency_key,
      schedule?.name,
      schedule?.namespace,
    ].join(" ").toLowerCase();
    return matchesNamespace && (!query || haystack.includes(query));
  });
}

function renderEvents() {
  const days = state.overview?.runs_by_day || [];
  const mode = state.eventMode;
  const values = days.map((day) => Number(day[mode] || 0));
  const total = values.reduce((sum, value) => sum + value, 0);
  const max = Math.max(1, ...values);

  els.eventSummary.textContent = total === 0
    ? `No ${eventModeLabel(mode).toLowerCase()} recorded in the last 14 days.`
    : `${total} ${eventModeLabel(mode).toLowerCase()} in the last 14 days.`;

  if (days.length === 0) {
    els.eventBars.innerHTML = `<span class="event-empty">No run history yet</span>`;
    return;
  }

  els.eventBars.innerHTML = days.map((day) => {
    const value = Number(day[mode] || 0);
    const height = value === 0 ? 3 : Math.max(12, Math.round((value / max) * 78));
    const label = `${day.date}: ${value} ${eventModeLabel(mode).toLowerCase()}`;
    return `<span class="event-bar ${escapeHtml(mode)}" title="${escapeHtml(label)}" aria-label="${escapeHtml(label)}" style="height:${height}px"></span>`;
  }).join("");
}

function renderChart() {
  const canvas = els.chart;
  const ctx = canvas.getContext("2d");
  const dpr = window.devicePixelRatio || 1;
  const rect = canvas.getBoundingClientRect();
  canvas.width = Math.max(1, Math.floor(rect.width * dpr));
  canvas.height = Math.max(1, Math.floor(276 * dpr));
  ctx.scale(dpr, dpr);

  const width = rect.width;
  const height = 276;
  ctx.clearRect(0, 0, width, height);
  ctx.fillStyle = "#ffffff";
  ctx.fillRect(0, 0, width, height);

  const days = state.overview?.runs_by_day || [];
  const values = days.map((day) => Number(day[state.chartMode] || 0));
  const max = Math.max(1, ...values);
  const padding = { top: 28, right: 14, bottom: 34, left: 42 };
  const chartWidth = width - padding.left - padding.right;
  const chartHeight = height - padding.top - padding.bottom;

  drawGrid(ctx, width, height, padding, chartHeight, max);
  drawBars(ctx, values, max, padding, chartWidth, chartHeight, chartColor(state.chartMode));
  drawXAxis(ctx, days, width, height, padding, chartWidth);
  if (values.reduce((sum, value) => sum + value, 0) === 0) {
    drawNoData(ctx, width, height);
  }
}

function renderChartLegend() {
  els.chartLegendItems.forEach((item) => {
    item.classList.toggle("active", item.dataset.chartMode === state.chartMode);
  });
}

function drawGrid(ctx, width, height, padding, chartHeight, max) {
  ctx.strokeStyle = "#dddddf";
  ctx.setLineDash([1, 3]);
  ctx.lineWidth = 1;
  ctx.fillStyle = "#777982";
  ctx.font = "12px Inter, sans-serif";
  for (let i = 0; i <= 4; i += 1) {
    const y = padding.top + (chartHeight / 4) * i;
    ctx.beginPath();
    ctx.moveTo(padding.left, y);
    ctx.lineTo(width - padding.right, y);
    ctx.stroke();
    const value = Math.max(0, max - (max / 4) * i);
    const label = max < 4 && i > 0 && i < 4 ? "" : String(Math.round(value));
    if (label) ctx.fillText(label, 16, y + 4);
  }
  ctx.setLineDash([]);
  ctx.strokeStyle = "#a7a7ad";
  ctx.beginPath();
  ctx.moveTo(padding.left, padding.top);
  ctx.lineTo(padding.left, height - padding.bottom);
  ctx.stroke();
}

function drawBars(ctx, values, max, padding, chartWidth, chartHeight, fill) {
  if (values.length === 0) return;
  const gap = 8;
  const barWidth = Math.max(8, (chartWidth - gap * Math.max(0, values.length - 1)) / Math.max(1, values.length));
  ctx.fillStyle = fill;
  values.forEach((value, index) => {
    const barHeight = value === 0 ? 2 : Math.max(4, (value / max) * chartHeight);
    const x = padding.left + index * (barWidth + gap);
    const y = padding.top + chartHeight - barHeight;
    ctx.fillRect(x, y, barWidth, barHeight);
  });
}

function drawXAxis(ctx, days, width, height, padding, chartWidth) {
  const labels = days.length > 0 ? days : [];
  ctx.fillStyle = "#777982";
  ctx.font = "12px Inter, sans-serif";
  labels.forEach((day, index) => {
    if (index % 2 !== 0 && labels.length > 8) return;
    const x = padding.left + (chartWidth / Math.max(1, labels.length - 1)) * index;
    ctx.fillText(day.date.slice(5).replace("-", "/"), Math.min(width - 52, x - 8), height - 10);
  });
}

function drawNoData(ctx, width, height) {
  ctx.fillStyle = "#777982";
  ctx.font = "13px Inter, sans-serif";
  ctx.textAlign = "center";
  ctx.fillText("No run activity in this period", width / 2, height / 2);
  ctx.textAlign = "left";
}

function chartColor(mode) {
  if (mode === "dispatched") return "#1ee355";
  if (mode === "failed") return "#ef476f";
  return "#4f1fe8";
}

function eventModeLabel(mode) {
  if (mode === "dispatched") return "Successful runs";
  if (mode === "failed") return "Failed runs";
  return "Runs";
}

function runTitle(run) {
  const schedule = scheduleByID(run.schedule_id);
  return schedule?.name || run.external_id || run.schedule_id;
}

function latestRunForSchedule(scheduleID) {
  return state.runs.find((run) => run.schedule_id === scheduleID) || null;
}

function currentView() {
  const value = window.location.hash.replace("#", "");
  if (value.startsWith("schedule/")) return "schedule-detail";
  return ["overview", "schedules", "runs"].includes(value) ? value : "overview";
}

function scheduleIDFromHash() {
  const value = window.location.hash.replace("#", "");
  if (!value.startsWith("schedule/")) return null;
  return decodeURIComponent(value.slice("schedule/".length));
}

function scheduleLabel(schedule) {
  const spec = schedule.schedule || {};
  if (spec.type === "interval") return `every ${spec.every_seconds}s`;
  if (spec.type === "once") return `once ${formatDateTime(spec.run_at)}`;
  return spec.expression || "-";
}

function scheduleRunSentence(schedule) {
  const spec = schedule.schedule || {};
  if (spec.type === "interval") return `Runs every ${spec.every_seconds} seconds`;
  if (spec.type === "once") return `Runs once at ${formatDateTime(spec.run_at)}`;
  return `Runs on ${spec.expression || "cron schedule"}`;
}

function openCreateScheduleDialog() {
  state.editingScheduleId = null;
  els.dialogTitle.textContent = "New Schedule";
  els.submitButton.textContent = "Create";
  els.form.reset();
  els.form.elements.namedItem("namespace").value = "default";
  els.form.elements.namedItem("type").value = "cron";
  els.form.elements.namedItem("timezone").value = "UTC";
  els.form.elements.namedItem("expression").value = "*/5 * * * *";
  els.form.elements.namedItem("payload").value = "{}";
  updateScheduleFormFields();
  els.dialog.showModal();
}

function openEditScheduleDialog() {
  const schedule = selectedSchedule();
  if (!schedule) return;
  state.editingScheduleId = schedule.id;
  els.dialogTitle.textContent = "Edit Schedule";
  els.submitButton.textContent = "Save";
  els.form.reset();
  els.form.elements.namedItem("name").value = schedule.name || "";
  els.form.elements.namedItem("namespace").value = schedule.namespace || "default";
  els.form.elements.namedItem("external_id").value = schedule.external_id || "";
  els.form.elements.namedItem("type").value = schedule.schedule?.type || "cron";
  els.form.elements.namedItem("timezone").value = schedule.schedule?.timezone || "UTC";
  els.form.elements.namedItem("expression").value = schedule.schedule?.expression || "";
  els.form.elements.namedItem("every_seconds").value = schedule.schedule?.every_seconds || "";
  els.form.elements.namedItem("run_at").value = schedule.schedule?.run_at ? toLocalDatetimeInput(schedule.schedule.run_at) : "";
  els.form.elements.namedItem("callback_url").value = schedule.callback?.url || "";
  els.form.elements.namedItem("payload").value = JSON.stringify(schedule.payload || {}, null, 2);
  updateScheduleFormFields();
  els.dialog.showModal();
}

function updateScheduleFormFields() {
  const type = els.scheduleTypeInput.value;
  els.scheduleFields.forEach((field) => {
    field.hidden = field.dataset.scheduleField !== type;
  });
}

function schedulePayloadFromForm() {
  const data = new FormData(els.form);
  let payload = {};
  const payloadText = String(data.get("payload") || "{}").trim();
  if (payloadText) {
    payload = JSON.parse(payloadText);
  }
  const type = String(data.get("type"));
  const body = {
    namespace: String(data.get("namespace") || "default"),
    external_id: String(data.get("external_id") || ""),
    name: String(data.get("name") || ""),
    enabled: true,
    schedule: {
      type,
      timezone: String(data.get("timezone") || "UTC"),
    },
    callback: {
      method: "POST",
      url: String(data.get("callback_url") || ""),
    },
    retry: {
      max_attempts: 3,
      backoff_seconds: [30, 120, 300],
    },
    payload,
  };
  if (type === "cron") body.schedule.expression = String(data.get("expression") || "");
  if (type === "interval") body.schedule.every_seconds = Number(data.get("every_seconds") || 60);
  if (type === "once") {
    const value = String(data.get("run_at") || "");
    body.schedule.run_at = value ? new Date(value).toISOString() : null;
  }
  return body;
}

async function saveSchedule(event) {
  event.preventDefault();
  const body = schedulePayloadFromForm();
  if (state.editingScheduleId) {
    const current = selectedSchedule();
    body.enabled = current ? current.enabled : true;
    const updated = await api(`/v1/schedules/${state.editingScheduleId}`, {
      method: "PUT",
      body: JSON.stringify(body),
    });
    state.selectedScheduleId = updated.id;
  } else {
    const created = await api("/v1/schedules", {
      method: "POST",
      body: JSON.stringify(body),
    });
    state.selectedScheduleId = created.id;
  }
  const savedScheduleID = state.selectedScheduleId;
  els.dialog.close();
  els.form.reset();
  state.editingScheduleId = null;
  await refresh();
  window.location.hash = `schedule/${encodeURIComponent(savedScheduleID)}`;
}

async function triggerSelected() {
  const schedule = selectedSchedule();
  if (!schedule) return;
  await api(`/v1/schedules/${schedule.id}/trigger`, { method: "POST", body: JSON.stringify({}) });
  await refresh();
}

async function toggleSelected() {
  const schedule = selectedSchedule();
  if (!schedule) return;
  const action = schedule.enabled ? "pause" : "resume";
  await api(`/v1/schedules/${schedule.id}/${action}`, { method: "POST" });
  await refresh();
}

async function deleteSelected() {
  const schedule = selectedSchedule();
  if (!schedule) return;
  const confirmed = window.confirm(`Delete schedule "${schedule.name}"? This also removes its run history.`);
  if (!confirmed) return;
  await api(`/v1/schedules/${schedule.id}`, { method: "DELETE" });
  state.selectedScheduleId = null;
  window.location.hash = "schedules";
  await refresh();
}

function formatDateTime(value) {
  if (!value) return "-";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "-";
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date);
}

function relativeTime(value) {
  const date = new Date(value);
  const diff = date.getTime() - Date.now();
  const abs = Math.abs(diff);
  if (abs < 60_000) return diff >= 0 ? "in < 1 minute" : "< 1 minute ago";
  const minutes = Math.round(abs / 60_000);
  if (minutes < 60) return diff >= 0 ? `in ${minutes} minutes` : `${minutes} minutes ago`;
  const hours = Math.round(minutes / 60);
  return diff >= 0 ? `in ${hours} hours` : `${hours} hours ago`;
}

function shortKey(value) {
  const text = String(value || "");
  return text.length <= 6 ? text || "-" : text.slice(-6);
}

function compactURL(value) {
  if (!value || value === "-") return "No endpoint configured";
  try {
    const url = new URL(value);
    return `${url.host}${url.pathname}`;
  } catch {
    return value;
  }
}

function toLocalDatetimeInput(value) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  const offsetMs = date.getTimezoneOffset() * 60_000;
  return new Date(date.getTime() - offsetMs).toISOString().slice(0, 16);
}

function escapeHtml(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

document.getElementById("refresh-button").addEventListener("click", refresh);
document.getElementById("new-schedule-button").addEventListener("click", openCreateScheduleDialog);
document.getElementById("sidebar-new-schedule-button").addEventListener("click", openCreateScheduleDialog);
document.getElementById("page-new-schedule-button").addEventListener("click", openCreateScheduleDialog);
document.getElementById("close-dialog").addEventListener("click", () => els.dialog.close());
document.getElementById("cancel-dialog").addEventListener("click", () => els.dialog.close());
els.form.addEventListener("submit", (event) => saveSchedule(event).catch((error) => alert(error.message)));
els.searchInput.addEventListener("input", () => {
  applyVisibleFilters();
});
els.namespaceFilter.addEventListener("change", () => {
  applyVisibleFilters();
});
els.chartMode.addEventListener("change", () => {
  state.chartMode = els.chartMode.value;
  renderChart();
  renderChartLegend();
});
els.chartLegendItems.forEach((item) => {
  item.addEventListener("click", () => {
    state.chartMode = item.dataset.chartMode;
    els.chartMode.value = state.chartMode;
    renderChart();
    renderChartLegend();
  });
});
els.eventMode.addEventListener("change", () => {
  state.eventMode = els.eventMode.value;
  renderEvents();
});
els.scheduleTypeInput.addEventListener("change", updateScheduleFormFields);
els.triggerButton.addEventListener("click", () => triggerSelected().catch((error) => alert(error.message)));
els.editButton.addEventListener("click", openEditScheduleDialog);
els.deleteButton.addEventListener("click", () => deleteSelected().catch((error) => alert(error.message)));
els.toggleButton.addEventListener("click", () => toggleSelected().catch((error) => alert(error.message)));
window.addEventListener("resize", renderChart);
window.addEventListener("hashchange", () => {
  state.selectedScheduleId = scheduleIDFromHash();
  render();
});

refresh().catch((error) => {
  console.error(error);
  els.runList.innerHTML = `<div class="empty-state">${escapeHtml(error.message)}</div>`;
});
