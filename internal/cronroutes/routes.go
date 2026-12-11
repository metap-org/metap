// Package cronroutes is the optional cron job admin endpoints (/admin/cron-jobs*) route group,
// mounted with web.BuildRouter(state, cors, cronroutes.Mount, ...). It lives outside package
// httpapi so a service that doesn't serve it doesn't link its dependencies.
// Admin-gated CRUD over metap's cron job store. Every route is in the admin access group, and the
// tenant always comes from the token via state.Permissions.ScopedTenant, never from
// the request body/path.
package cronroutes

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/web"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/jobs/cron"
)

const cronJobPath = "/admin/cron-jobs/{id}"

// msgRunNotFound answers for a run that does not exist or is not the caller's.
const msgRunNotFound = "Workflow run not found."

func cronNotFound(w http.ResponseWriter) {
	web.Error(
		w,
		action.NewError(http.StatusNotFound, errcode.CronJobNotFound, "Cron job not found."),
	)
}

func cronValidationError(w http.ResponseWriter, message string) {
	web.Error(w, action.BadRequest(message))
}

type createCronJobBody struct {
	Name                string          `json:"name"`
	TriggerType         string          `json:"triggerType,omitempty"`
	TriggerConfig       json.RawMessage `json:"triggerConfig,omitempty"`
	CronExpr            *string         `json:"cronExpr,omitempty"`
	Timezone            string          `json:"timezone,omitempty"`
	TargetType          string          `json:"targetType"`
	TargetConfig        json.RawMessage `json:"targetConfig"`
	DispatchMode        string          `json:"dispatchMode,omitempty"`
	MaxAttempts         int32           `json:"maxAttempts,omitempty"`
	RetryBackoffSeconds int32           `json:"retryBackoffSeconds,omitempty"`
	EnabledSet          *bool           `json:"enabled,omitempty"`
}

func (b *createCronJobBody) applyDefaults() {
	if b.TriggerType == "" {
		b.TriggerType = string(cron.TriggerSchedule)
	}
	if b.Timezone == "" {
		b.Timezone = "UTC"
	}
	if b.DispatchMode == "" {
		b.DispatchMode = string(cron.DispatchOutbox)
	}
	if b.MaxAttempts == 0 {
		b.MaxAttempts = 1
	}
	if b.RetryBackoffSeconds == 0 {
		b.RetryBackoffSeconds = 30
	}
}
func (b *createCronJobBody) enabled() bool {
	return b.EnabledSet == nil || *b.EnabledSet
}

type onTransitionTriggerConfig struct {
	Entity string `json:"entity"`
	Action string `json:"action"`
}
type onRecordEventTriggerConfig struct {
	Entity string `json:"entity"`
	Event  string `json:"event"`
}

// validateTrigger is shared by create/update: triggerType "schedule" needs a valid cronExpr/
// timezone; "on_transition" needs triggerConfig to parse as {entity, action} with both
// non-empty; "on_record_event" needs triggerConfig as {entity, event} with event one of
// created/updated/deleted. Returns ("", true) on success, else the error message to send.
func validateTrigger(
	triggerType string,
	triggerConfig json.RawMessage,
	cronExpr *string,
	timezone string,
) (string, bool) {
	const unknown = "`triggerType` must be one of: schedule, on_transition, on_record_event."
	tt, ok := cron.ParseTriggerType(triggerType)
	if !ok {
		return unknown, false
	}
	var msg string
	switch tt {
	case cron.TriggerSchedule:
		msg = scheduleProblem(cronExpr, timezone)
	case cron.TriggerOnTransition:
		msg = onTransitionProblem(triggerConfig)
	case cron.TriggerOnRecordEvent:
		msg = onRecordEventProblem(triggerConfig)
	default:
		msg = unknown
	}
	return msg, msg == ""
}

func scheduleProblem(cronExpr *string, timezone string) string {
	if cronExpr == nil {
		return "`cronExpr` is required when `triggerType` is \"schedule\"."
	}
	if err := cron.ValidateSchedule(*cronExpr, timezone); err != nil {
		return err.Error()
	}
	return ""
}

func onTransitionProblem(triggerConfig json.RawMessage) string {
	if triggerConfig == nil {
		return "`triggerConfig` ({entity, action}) is required when `triggerType` is \"on_transition\"."
	}
	var cfg onTransitionTriggerConfig
	if err := json.Unmarshal(triggerConfig, &cfg); err != nil {
		return "`triggerConfig` must be `{ entity: string, action: string }`."
	}
	if strings.TrimSpace(cfg.Entity) == "" || strings.TrimSpace(cfg.Action) == "" {
		return "`triggerConfig.entity`/`triggerConfig.action` must not be empty."
	}
	return ""
}

func onRecordEventProblem(triggerConfig json.RawMessage) string {
	if triggerConfig == nil {
		return "`triggerConfig` ({entity, event}) is required when `triggerType` is \"on_record_event\"."
	}
	var cfg onRecordEventTriggerConfig
	if err := json.Unmarshal(triggerConfig, &cfg); err != nil {
		return "`triggerConfig` must be `{ entity: string, event: string }`."
	}
	if strings.TrimSpace(cfg.Entity) == "" {
		return "`triggerConfig.entity` must not be empty."
	}
	if !isRecordEvent(cfg.Event) {
		return "`triggerConfig.event` must be one of: created, updated, deleted."
	}
	return ""
}

func isRecordEvent(event string) bool {
	return event == "created" || event == "updated" || event == "deleted"
}

type stepActivity struct {
	TargetType   string          `json:"targetType"`
	TargetConfig json.RawMessage `json:"targetConfig,omitempty"`
}

// validateWaitEventConfig: a wait_event step's own targetConfig needs entity non-empty and
// exactly one of action/event set (event one of created/updated/deleted).
func validateWaitEventConfig(index int, targetConfig json.RawMessage) (string, bool) {
	at := stepAt(index)
	var cfg cron.WaitEventTargetConfig
	if err := json.Unmarshal(targetConfig, &cfg); err != nil {
		return at + ".targetConfig` must be `{ entity: string, action?: string, event?: string }`.", false
	}
	if strings.TrimSpace(cfg.Entity) == "" {
		return at + ".targetConfig.entity` must not be empty.", false
	}
	switch {
	case cfg.Action != nil && cfg.Event == nil && strings.TrimSpace(*cfg.Action) != "":
		return "", true
	case cfg.Action == nil && cfg.Event != nil && isRecordEvent(*cfg.Event):
		return "", true
	case cfg.Action == nil && cfg.Event != nil:
		return at + ".targetConfig.event` must be one of: created, updated, deleted.", false
	default:
		return at + ".targetConfig` must set exactly one of `action`/`event`.", false
	}
}

// stepAt opens the quoted path of one step in a message.
func stepAt(index int) string {
	return "`targetConfig.steps[" + strconv.Itoa(index) + "]"
}

// validateTargetConfig: targetType "steps" needs targetConfig.steps to be a non-empty array of
// {targetType, targetConfig} activities, each one of the other five (rejecting nested "steps").
func validateTargetConfig(targetType string, targetConfig json.RawMessage) (string, bool) {
	tt, _ := cron.ParseTargetType(targetType)
	if tt == cron.TargetWaitEvent {
		return "`targetType` \"wait_event\" is only valid as a step inside a \"steps\" chain, not as a job's own targetType.", false
	}
	if tt != cron.TargetSteps {
		return "", true
	}
	var obj struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(targetConfig, &obj); err != nil || obj.Steps == nil {
		return "`targetConfig.steps` (a non-empty array) is required when `targetType` is \"steps\".", false
	}
	if len(obj.Steps) == 0 {
		return "`targetConfig.steps` must not be empty.", false
	}
	for index, step := range obj.Steps {
		if msg, ok := validateStep(index, step); !ok {
			return msg, false
		}
	}
	return "", true
}

func validateStep(index int, step json.RawMessage) (string, bool) {
	at := stepAt(index)
	var activity stepActivity
	if err := json.Unmarshal(step, &activity); err != nil {
		return at + "` must be `{ targetType: string, targetConfig: object }`.", false
	}
	stepType, ok := cron.ParseTargetType(activity.TargetType)
	switch {
	case !ok:
		return at + ".targetType` must be one of: workflow_transition, bulk_query_action, webhook, email, wait_event.", false
	case stepType == cron.TargetSteps:
		return at + ".targetType` cannot be \"steps\" (chains cannot nest).", false
	case stepType == cron.TargetWaitEvent:
		return validateWaitEventConfig(index, activity.TargetConfig)
	}
	return "", true
}

func createCronJob(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	var body createCronJobBody
	if !web.DecodeJSONBody(w, r, &body) {
		return
	}
	body.applyDefaults()
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	if _, ok := cron.ParseTargetType(body.TargetType); !ok {
		cronValidationError(
			w,
			"`targetType` must be one of: workflow_transition, bulk_query_action, webhook, email, steps.",
		)
		return
	}
	if msg, ok := validateTargetConfig(body.TargetType, body.TargetConfig); !ok {
		cronValidationError(w, msg)
		return
	}
	if missing, bad, err := cron.MissingCredential(
		r.Context(),
		state.Pool,
		tenantID,
		cron.ReferencedCredentials(body.TargetType, body.TargetConfig),
	); err != nil {
		web.Error(w, err)
		return
	} else if bad {
		cronValidationError(
			w,
			"`targetConfig.credentialId` "+missing.String()+" is not one of this workspace's credentials.",
		)
		return
	}
	if _, ok := cron.ParseDispatchMode(body.DispatchMode); !ok {
		cronValidationError(w, "`dispatchMode` must be one of: outbox, direct.")
		return
	}
	if body.MaxAttempts < 1 {
		cronValidationError(w, "`maxAttempts` must be at least 1.")
		return
	}
	if body.RetryBackoffSeconds < 0 {
		cronValidationError(w, "`retryBackoffSeconds` must be non-negative.")
		return
	}
	if msg, ok := validateTrigger(
		body.TriggerType,
		body.TriggerConfig,
		body.CronExpr,
		body.Timezone,
	); !ok {
		cronValidationError(w, msg)
		return
	}

	createdBy := web.ParseOptionalUUID(rc.UserID)
	input := cron.NewCronJob{
		Name:                body.Name,
		TriggerType:         body.TriggerType,
		TriggerConfig:       body.TriggerConfig,
		CronExpr:            body.CronExpr,
		Timezone:            body.Timezone,
		TargetType:          body.TargetType,
		TargetConfig:        body.TargetConfig,
		DispatchMode:        body.DispatchMode,
		MaxAttempts:         body.MaxAttempts,
		RetryBackoffSeconds: body.RetryBackoffSeconds,
		Enabled:             body.enabled(),
	}
	job, err := cron.CreateJob(r.Context(), state.Pool, tenantID, input, createdBy)
	if err != nil {
		web.Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"data": job})
}

func listCronJobs(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	jobs, err := cron.ListJobs(r.Context(), state.Pool, tenantID)
	if err != nil {
		web.Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": jobs})
}

func getCronJob(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		cronNotFound(w)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	job, err := cron.GetJob(r.Context(), state.Pool, tenantID, id)
	if err != nil {
		web.Error(w, err)
		return
	}
	if job == nil {
		cronNotFound(w)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": job})
}

type updateCronJobBody struct {
	Name                *string         `json:"name,omitempty"`
	TriggerType         *string         `json:"triggerType,omitempty"`
	TriggerConfig       json.RawMessage `json:"triggerConfig,omitempty"`
	CronExpr            *string         `json:"cronExpr,omitempty"`
	Timezone            *string         `json:"timezone,omitempty"`
	TargetType          *string         `json:"targetType,omitempty"`
	TargetConfig        json.RawMessage `json:"targetConfig,omitempty"`
	DispatchMode        *string         `json:"dispatchMode,omitempty"`
	MaxAttempts         *int32          `json:"maxAttempts,omitempty"`
	RetryBackoffSeconds *int32          `json:"retryBackoffSeconds,omitempty"`
	Enabled             *bool           `json:"enabled,omitempty"`
}

func updateCronJob(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		cronNotFound(w)
		return
	}
	var body updateCronJobBody
	if !web.DecodeJSONBody(w, r, &body) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	if msg := body.problem(); msg != "" {
		cronValidationError(w, msg)
		return
	}
	check := jobCheck{
		w:      w,
		r:      r,
		state:  state,
		tenant: tenantID,
		id:     id,
		body:   body,
	}
	if !check.credentials() || !check.ranges() || !check.effectiveTrigger() ||
		!check.effectiveTarget() {
		return
	}

	update := cron.JobUpdate{
		Name:                body.Name,
		TriggerType:         body.TriggerType,
		TriggerConfig:       body.TriggerConfig,
		CronExpr:            body.CronExpr,
		Timezone:            body.Timezone,
		TargetType:          body.TargetType,
		TargetConfig:        body.TargetConfig,
		DispatchMode:        body.DispatchMode,
		MaxAttempts:         body.MaxAttempts,
		RetryBackoffSeconds: body.RetryBackoffSeconds,
		Enabled:             body.Enabled,
	}
	job, err := cron.UpdateJob(r.Context(), state.Pool, tenantID, id, update)
	if err != nil {
		web.Error(w, err)
		return
	}
	if job == nil {
		cronNotFound(w)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": job})
}

// problem is what is wrong with the values of the update taken on their own.
func (body updateCronJobBody) problem() string {
	if body.TargetType != nil {
		if _, ok := cron.ParseTargetType(*body.TargetType); !ok {
			return "`targetType` must be one of: workflow_transition, bulk_query_action, webhook, email, steps."
		}
	}
	if body.DispatchMode != nil {
		if _, ok := cron.ParseDispatchMode(*body.DispatchMode); !ok {
			return "`dispatchMode` must be one of: outbox, direct."
		}
	}
	return ""
}

// jobCheck checks an update against the job it changes. Each method answers the request itself when
// it returns false.
type jobCheck struct {
	w          http.ResponseWriter
	r          *http.Request
	state      *web.State
	tenant, id uuid.UUID
	body       updateCronJobBody
}

func (c jobCheck) refuse(message string) bool {
	cronValidationError(c.w, message)
	return false
}

// existing loads the job being updated; nil means the request has been answered.
func (c jobCheck) existing() *cron.CronJob {
	job, err := cron.GetJob(c.r.Context(), c.state.Pool, c.tenant, c.id)
	if err != nil {
		web.Error(c.w, err)
		return nil
	}
	if job == nil {
		cronNotFound(c.w)
	}
	return job
}

// credentials checks that every credential a new targetConfig names is one of the workspace's.
func (c jobCheck) credentials() bool {
	if c.body.TargetConfig == nil {
		return true
	}
	targetType := ""
	if c.body.TargetType != nil {
		targetType = *c.body.TargetType
	} else if job, err := cron.GetJob(c.r.Context(), c.state.Pool, c.tenant, c.id); err != nil {
		web.Error(c.w, err)
		return false
	} else if job != nil {
		targetType = job.TargetType
	}
	missing, bad, err := cron.MissingCredential(
		c.r.Context(),
		c.state.Pool,
		c.tenant,
		cron.ReferencedCredentials(targetType, c.body.TargetConfig),
	)
	if err != nil {
		web.Error(c.w, err)
		return false
	}
	if bad {
		return c.refuse(
			"`targetConfig.credentialId` " + missing.String() + " is not one of this workspace's credentials.",
		)
	}
	return true
}

func (c jobCheck) ranges() bool {
	if c.body.MaxAttempts != nil && *c.body.MaxAttempts < 1 {
		return c.refuse("`maxAttempts` must be at least 1.")
	}
	if c.body.RetryBackoffSeconds != nil && *c.body.RetryBackoffSeconds < 0 {
		return c.refuse("`retryBackoffSeconds` must be non-negative.")
	}
	return true
}

// effectiveTrigger validates the trigger as it will be (the stored value where the request does not
// change it), so an update cannot leave a schedule that cannot be computed or a malformed config.
func (c jobCheck) effectiveTrigger() bool {
	b := c.body
	if b.TriggerType == nil && b.TriggerConfig == nil && b.CronExpr == nil && b.Timezone == nil {
		return true
	}
	job := c.existing()
	if job == nil {
		return false
	}
	triggerConfig := job.TriggerConfig
	if b.TriggerConfig != nil {
		triggerConfig = b.TriggerConfig
	}
	cronExpr := job.CronExpr
	if b.CronExpr != nil {
		cronExpr = b.CronExpr
	}
	msg, ok := validateTrigger(
		valueOr(b.TriggerType, job.TriggerType),
		triggerConfig,
		cronExpr,
		valueOr(b.Timezone, job.Timezone),
	)
	if !ok {
		return c.refuse(msg)
	}
	return true
}

// effectiveTarget is the same for the target.
func (c jobCheck) effectiveTarget() bool {
	if c.body.TargetType == nil && c.body.TargetConfig == nil {
		return true
	}
	job := c.existing()
	if job == nil {
		return false
	}
	targetConfig := job.TargetConfig
	if c.body.TargetConfig != nil {
		targetConfig = c.body.TargetConfig
	}
	if msg, ok := validateTargetConfig(
		valueOr(c.body.TargetType, job.TargetType),
		targetConfig,
	); !ok {
		return c.refuse(msg)
	}
	return true
}

func valueOr(v *string, fallback string) string {
	if v != nil {
		return *v
	}
	return fallback
}

func deleteCronJob(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		cronNotFound(w)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	if err := cron.DeleteJob(r.Context(), state.Pool, tenantID, id); err != nil {
		web.Error(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func listCronJobRuns(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		cronNotFound(w)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	limit := int64(50)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	runs, err := cron.ListJobRuns(r.Context(), state.Pool, tenantID, id, limit)
	if err != nil {
		web.Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": runs})
}

// getWorkflowRun is step-level progress for one TargetType::Steps firing — the workflow_runs
// counterpart to listCronJobRuns's plain CronJobRun row. 404 both when the job isn't a "steps"
// job and when the cron_job_runs row belongs to a different job than jobId names in the path.
func getWorkflowRun(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	jobID, err := uuid.Parse(r.PathValue("jobId"))
	if err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusNotFound,
				"workflow_run_not_found",
				msgRunNotFound,
			),
		)
		return
	}
	runID, err := uuid.Parse(r.PathValue("runId"))
	if err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusNotFound,
				"workflow_run_not_found",
				msgRunNotFound,
			),
		)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	run, err := cron.GetWorkflowRunByCronJobRun(r.Context(), state.Pool, tenantID, runID)
	if err != nil {
		web.Error(w, err)
		return
	}
	if run == nil || run.JobID != jobID {
		web.Error(
			w,
			action.NewError(
				http.StatusNotFound,
				"workflow_run_not_found",
				msgRunNotFound,
			),
		)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": run})
}

func Mount(r *router.Router, state *web.State) {
	acc := web.AccessGroups(r, state)
	wrap := func(h func(http.ResponseWriter, *http.Request, *web.State)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, state) }
	}
	acc.Admin.Get("/admin/cron-jobs", wrap(listCronJobs))
	acc.Admin.Post("/admin/cron-jobs", wrap(createCronJob))
	acc.Admin.Get(cronJobPath, wrap(getCronJob))
	acc.Admin.Patch(cronJobPath, wrap(updateCronJob))
	acc.Admin.Delete(cronJobPath, wrap(deleteCronJob))
	acc.Admin.Get("/admin/cron-jobs/{id}/runs", wrap(listCronJobRuns))
	acc.Admin.Get("/admin/cron-jobs/{jobId}/runs/{runId}/workflow-run", wrap(getWorkflowRun))
}
