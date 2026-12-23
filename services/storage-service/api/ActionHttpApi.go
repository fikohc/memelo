package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/fikohc/memelo/storage-service/service/action"
	"github.com/google/uuid"
)

// maxActionBody caps an action's JSON body.
const maxActionBody = 1 << 20

// ActionStartResponse answers POST /actions/{name}.
type ActionStartResponse struct {
	JobId string `json:"job_id"`
}

// ActionChildrenResponse counts an action job's children.
type ActionChildrenResponse struct {
	Total      int `json:"total"`
	Unfinished int `json:"unfinished"`
	Done       int `json:"done"`
	Duplicate  int `json:"duplicate"`
	Failed     int `json:"failed"`
}

// ActionStatusResponse answers GET /actions/jobs/{id}.
type ActionStatusResponse struct {
	JobId     string                 `json:"job_id"`
	Action    string                 `json:"action"`
	Status    string                 `json:"status"`
	Error     string                 `json:"error,omitempty"`
	Listed    int                    `json:"listed"`
	Exhausted bool                   `json:"exhausted"`
	Children  ActionChildrenResponse `json:"children"`
}

// ActionListResponse answers GET /actions.
type ActionListResponse struct {
	Actions []string `json:"actions"`
}

type errorResponse struct {
	Error string `json:"error"`
}

// ActionHttpApi serves actions over plain HTTP:
//
//	GET  /actions            the registered actions
//	POST /actions/{name}     start one; the body is the action's JSON params
//	GET  /actions/jobs/{id}  the progress of an action job
type ActionHttpApi struct {
	actions action.Service
	log     *slog.Logger
}

func NewActionHttpApi(actions action.Service) *ActionHttpApi {
	return &ActionHttpApi{actions: actions, log: slog.With("service", "ActionHttpApi")}
}

// Register adds the routes to mux.
func (a *ActionHttpApi) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /actions", a.list)
	mux.HandleFunc("POST /actions/{name}", a.start)
	mux.HandleFunc("GET /actions/jobs/{id}", a.status)
}

func (a *ActionHttpApi) list(w http.ResponseWriter, _ *http.Request) {
	a.write(w, http.StatusOK, ActionListResponse{Actions: a.actions.Names()})
}

func (a *ActionHttpApi) start(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxActionBody))
	if err != nil {
		a.write(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	if len(body) > 0 && !json.Valid(body) {
		a.write(w, http.StatusBadRequest, errorResponse{Error: "body is not JSON"})
		return
	}
	id, err := a.actions.Start(r.Context(), r.PathValue("name"), body)
	switch {
	case errors.Is(err, action.ErrUnknownAction):
		a.write(w, http.StatusNotFound, errorResponse{Error: err.Error()})
	case errors.Is(err, action.ErrBadParams):
		a.write(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
	case err != nil:
		a.log.ErrorContext(r.Context(), "Start action failed", "action", r.PathValue("name"), "error", err)
		a.write(w, http.StatusInternalServerError, errorResponse{Error: "start action failed"})
	default:
		a.write(w, http.StatusAccepted, ActionStartResponse{JobId: id.String()})
	}
}

func (a *ActionHttpApi) status(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		a.write(w, http.StatusNotFound, errorResponse{Error: "action job not found"})
		return
	}
	st, err := a.actions.Status(r.Context(), id)
	switch {
	case errors.Is(err, action.ErrJobNotFound):
		a.write(w, http.StatusNotFound, errorResponse{Error: err.Error()})
	case err != nil:
		a.log.ErrorContext(r.Context(), "Action status failed", "jobId", id, "error", err)
		a.write(w, http.StatusInternalServerError, errorResponse{Error: "action status failed"})
	default:
		a.write(w, http.StatusOK, ActionStatusResponse{
			JobId:     st.JobId.String(),
			Action:    st.Action,
			Status:    string(st.Status),
			Error:     st.Error,
			Listed:    st.Listed,
			Exhausted: st.Exhausted,
			Children: ActionChildrenResponse{
				Total:      st.Children.Total,
				Unfinished: st.Children.Unfinished,
				Done:       st.Children.Done,
				Duplicate:  st.Children.Duplicate,
				Failed:     st.Children.Failed,
			},
		})
	}
}

func (a *ActionHttpApi) write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		a.log.Warn("Write action response failed", "error", err)
	}
}
