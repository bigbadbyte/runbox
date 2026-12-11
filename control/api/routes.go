package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/bigbadbyte/runbox/control/store"
)

// maxBody caps a request body (a workflow file is far smaller).
const maxBody = 1 << 20

// routes are the API's endpoints (add one: add an entry).
var routes = []route{
	{Method: "POST", Path: "/api/v1/runs", Scope: ScopeWrite, Summary: "Submit a workflow run",
		Request: SubmitRequest{}, Response: RunJSON{}, Status: http.StatusCreated, handle: (*Server).submit},
	{Method: "GET", Path: "/api/v1/runs", Scope: ScopeRead, Summary: "List runs, newest first",
		Query: []string{"workflow", "state", "limit"}, Response: RunList{}, Status: http.StatusOK, handle: (*Server).listRuns},
	{Method: "GET", Path: "/api/v1/runs/{id}", Scope: ScopeRead, Summary: "Get a run",
		Response: RunJSON{}, Status: http.StatusOK, handle: (*Server).getRun},
	{Method: "POST", Path: "/api/v1/runs/{id}/cancel", Scope: ScopeWrite, Summary: "Cancel a run",
		Response: RunJSON{}, Status: http.StatusOK, handle: (*Server).cancel},
	{Method: "POST", Path: "/api/v1/runs/{id}/approve", Scope: ScopeWrite,
		Summary:  "Approve a run waiting for its environments' reviewers (a reviewer or an admin)",
		Response: RunJSON{}, Status: http.StatusOK, handle: (*Server).approve},
	{Method: "POST", Path: "/api/v1/runs/{id}/reject", Scope: ScopeWrite,
		Summary:  "Reject a run waiting for its environments' reviewers: it fails (a reviewer or an admin)",
		Response: RunJSON{}, Status: http.StatusOK, handle: (*Server).reject},
	{Method: "POST", Path: "/api/v1/runs/{id}/rerun", Scope: ScopeWrite,
		Summary: "Re-run a finished run as a new run (failed: only its jobs that didn't succeed, and what they need)",
		Request: RerunRequest{}, Response: RunJSON{}, Status: http.StatusCreated, handle: (*Server).rerun},
	{Method: "GET", Path: "/api/v1/runs/{id}/events", Scope: ScopeRead, Summary: "Read a run's events after a sequence number",
		Query: []string{"after", "limit"}, Response: EventList{}, Status: http.StatusOK, handle: (*Server).events},
	{Method: "GET", Path: "/api/v1/runs/{id}/stream", Scope: ScopeRead,
		Summary: "Follow a run's events as Server-Sent Events (resume: ?after or Last-Event-ID) until it ends",
		Query:   []string{"after"}, Response: EventJSON{}, Status: http.StatusOK, Stream: true, handle: (*Server).stream},
	{Method: "PUT", Path: "/api/v1/workflows/{name}", Scope: ScopeWrite, Summary: "Push a workflow version (its source's SHA-256; kept as it is)",
		Request: WorkflowRequest{}, Response: WorkflowJSON{}, Status: http.StatusOK, handle: (*Server).putWorkflow},
	{Method: "GET", Path: "/api/v1/workflows", Scope: ScopeRead, Summary: "List workflow versions, newest first",
		Query: []string{"name"}, Response: WorkflowList{}, Status: http.StatusOK, handle: (*Server).listWorkflows},
	{Method: "GET", Path: "/api/v1/workflows/{name}", Scope: ScopeRead, Summary: "Get a workflow version (default: the newest)",
		Query: []string{"version"}, Response: WorkflowJSON{}, Status: http.StatusOK, handle: (*Server).getWorkflow},
	{Method: "POST", Path: "/api/v1/hooks/{forge}", Public: true,
		Summary:  "A forge webhook (no token: its signature, made with a configured hook's secret); fires the matching registered workflows",
		Response: HookReply{}, Status: http.StatusOK, handle: (*Server).hook},
	{Method: "GET", Path: "/api/v1/vars", Scope: ScopeVarsRead, Summary: "List the variables with their values",
		Response: VarsJSON{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).listVars},
	{Method: "PUT", Path: "/api/v1/vars/{name}", Scope: ScopeVarsWrite, Summary: "Set a variable",
		Request: ValueRequest{}, Response: Ack{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).setVar},
	{Method: "DELETE", Path: "/api/v1/vars/{name}", Scope: ScopeVarsWrite, Summary: "Delete a variable",
		Response: Ack{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).delVar},
	{Method: "GET", Path: "/api/v1/secrets", Scope: ScopeSecrets, Summary: "List the secrets' names (values never come back)",
		Response: NamesJSON{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).listSecrets},
	{Method: "PUT", Path: "/api/v1/secrets/{name}", Scope: ScopeSecrets, Summary: "Set a secret (write-only)",
		Request: ValueRequest{}, Response: Ack{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).setSecret},
	{Method: "DELETE", Path: "/api/v1/secrets/{name}", Scope: ScopeSecrets, Summary: "Delete a secret",
		Response: Ack{}, Status: http.StatusOK, Query: scopeQuery, handle: (*Server).delSecret},
	{Method: "POST", Path: "/api/v1/worker/lease", Scope: ScopeWork, Summary: "Lease a run this worker's labels can run (no lease: none queued)",
		Request: LeaseRequest{}, Response: LeaseReply{}, Status: http.StatusOK, handle: (*Server).lease},
	{Method: "POST", Path: "/api/v1/worker/heartbeat", Scope: ScopeWork, Summary: "Renew a lease (409 stale: it was lost)",
		Request: LeaseJSON{}, Response: LeaseJSON{}, Status: http.StatusOK, handle: (*Server).heartbeat},
	{Method: "POST", Path: "/api/v1/worker/complete", Scope: ScopeWork, Summary: "End a lease's queue item",
		Request: LeaseJSON{}, Response: Ack{}, Status: http.StatusOK, handle: (*Server).complete},
	{Method: "POST", Path: "/api/v1/worker/start", Scope: ScopeWork, Summary: "Start the leased run; returns it with its workflow",
		Request: LeaseJSON{}, Response: WorkJSON{}, Status: http.StatusOK, handle: (*Server).start},
	{Method: "POST", Path: "/api/v1/worker/values", Scope: ScopeWork,
		Summary: "Read the leased run's vars and the secrets its jobs may see (only for the lease holder)",
		Request: LeaseJSON{}, Response: ValuesJSON{}, Status: http.StatusOK, handle: (*Server).values},
	{Method: "POST", Path: "/api/v1/worker/state", Scope: ScopeWork, Summary: "Read the leased run's state (cancelled: stop it)",
		Request: LeaseJSON{}, Response: StateJSON{}, Status: http.StatusOK, handle: (*Server).runState},
	{Method: "POST", Path: "/api/v1/worker/events", Scope: ScopeWork, Summary: "Record events of the leased run",
		Request: RecordRequest{}, Response: Ack{}, Status: http.StatusOK, handle: (*Server).record},
	{Method: "POST", Path: "/api/v1/worker/finish", Scope: ScopeWork, Summary: "End the leased run",
		Request: FinishRequest{}, Response: Ack{}, Status: http.StatusOK, handle: (*Server).finish},
	{Method: "PUT", Path: "/api/v1/worker/artifacts/{name}", Scope: ScopeWork,
		Summary: "Store an artifact of the leased run (the lease in the query; names are written once)",
		Query:   leaseQuery, Upload: true, Response: Ack{}, Status: http.StatusCreated, handle: (*Server).putArtifact},
	{Method: "GET", Path: "/api/v1/worker/artifacts", Scope: ScopeWork, Summary: "List the leased run's artifacts",
		Query: leaseQuery, Response: ArtifactList{}, Status: http.StatusOK, handle: (*Server).leaseArtifacts},
	{Method: "GET", Path: "/api/v1/worker/artifacts/{name}", Scope: ScopeWork, Summary: "Read an artifact of the leased run",
		Query: leaseQuery, Download: true, Status: http.StatusOK, handle: (*Server).leaseArtifact},
	{Method: "GET", Path: "/api/v1/runs/{id}/artifacts", Scope: ScopeRead, Summary: "List a run's artifacts",
		Response: ArtifactList{}, Status: http.StatusOK, handle: (*Server).runArtifacts},
	{Method: "GET", Path: "/api/v1/runs/{id}/artifacts/{name}", Scope: ScopeRead, Summary: "Download an artifact of a run",
		Download: true, Status: http.StatusOK, handle: (*Server).runArtifact},
	{Method: "GET", Path: "/api/v1/admin/pools", Scope: ScopeAdmin, Summary: "List the pools and their registered runners",
		Response: PoolList{}, Status: http.StatusOK, handle: (*Server).pools},
	{Method: "DELETE", Path: "/api/v1/admin/pools/{pool}/runners/{id}", Scope: ScopeAdmin, Summary: "Revoke a pool's runner",
		Response: Ack{}, Status: http.StatusOK, handle: (*Server).revokeRunner},
	{Method: "GET", Path: "/api/v1/admin/workers", Scope: ScopeAdmin, Summary: "List the live leases: which worker runs what",
		Response: WorkerList{}, Status: http.StatusOK, handle: (*Server).workers},
	{Method: "GET", Path: "/api/v1/admin/tokens", Scope: ScopeAdmin, Summary: "List the API tokens' names and scopes",
		Response: TokenList{}, Status: http.StatusOK, handle: (*Server).listTokens},
	{Method: "POST", Path: "/api/v1/admin/tokens", Scope: ScopeAdmin, Summary: "Issue an API token (shown once)",
		Request: TokenRequest{}, Response: TokenReply{}, Status: http.StatusCreated, handle: (*Server).issueToken},
	{Method: "DELETE", Path: "/api/v1/admin/tokens/{name}", Scope: ScopeAdmin, Summary: "Revoke an API token by name",
		Response: Ack{}, Status: http.StatusOK, handle: (*Server).revokeToken},
	{Method: "POST", Path: "/api/v1/pool/runners", Scope: ScopePool,
		Summary: "Register a single-use runner of this pool; its token (shown once) may lease one run",
		Request: RegisterRequest{}, Response: Registration{}, Status: http.StatusCreated, handle: (*Server).register},
	{Method: "DELETE", Path: "/api/v1/pool/runners/{id}", Scope: ScopePool, Summary: "Revoke a runner of this pool",
		Response: Ack{}, Status: http.StatusOK, handle: (*Server).revoke},
	{Method: "GET", Path: "/api/v1/pool/status", Scope: ScopePool,
		Summary: "This pool's demand (queued runs its comma-separated labels and runner capacity cpus, memoryMB, diskMB can serve) and runners",
		Query:   []string{"labels", "cpus", "memoryMB", "diskMB"}, Response: PoolStatus{}, Status: http.StatusOK, handle: (*Server).poolStatus},
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) error {
	limit, err := intParam(r, "limit")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	runs, err := s.Store.ListRuns(r.Context(), store.Filter{Workflow: q.Get("workflow"), State: store.State(q.Get("state")), Limit: int(limit)})
	if err != nil {
		return err
	}
	out := RunList{Runs: []RunJSON{}}
	for _, run := range runs {
		out.Runs = append(out.Runs, runJSON(run))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) error {
	run, err := s.Store.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, runJSON(run))
	return nil
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) error {
	run, err := s.cancelRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, runJSON(run))
	return nil
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	after, err := intParam(r, "after")
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit")
	if err != nil {
		return err
	}
	evs, err := s.Store.Events(r.Context(), r.PathValue("id"), after, int(limit))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, eventList(evs, after))
	return nil
}

// intParam reads an optional non-negative integer query parameter.
func intParam(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, &badRequest{msg: name + ": want a non-negative integer"}
	}
	return n, nil
}

// decode reads a JSON body (unknown fields refused, size capped).
func decode(w http.ResponseWriter, r *http.Request, into any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return &badRequest{msg: "body too large"}
		}
		return &badRequest{msg: "body: " + err.Error()}
	}
	return nil
}
