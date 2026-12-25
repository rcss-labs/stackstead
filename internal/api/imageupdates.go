package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/imageupdate"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

// ImageUpdatesAPI backs the update centre; *imageupdate.Service satisfies it.
type ImageUpdatesAPI interface {
	List(ctx context.Context, stack string) ([]apitypes.ImageUpdate, error)
	History(ctx context.Context, stack string) ([]apitypes.ImageUpdateRun, error)
	Schedule(ctx context.Context) (interval int, last, next time.Time, err error)
	SetInterval(ctx context.Context, seconds int) error
	Checking() bool
	CheckNow(stack string) bool
	Changes(ctx context.Context, stack, service, tag string) (apitypes.ImageChanges, error)
	Start(ctx context.Context, req imageupdate.Request) (stacks.Operation, error)
	Preview(ctx context.Context, req imageupdate.Request) ([]byte, string, error)
	Rollback(ctx context.Context, stack, service string) (stacks.Operation, error)
	SetPolicy(ctx context.Context, stack, service, policy string) (apitypes.ImageUpdate, error)
	SetSkip(ctx context.Context, stack, service, digest, tag string) (apitypes.ImageUpdate, error)
	ClearSkip(ctx context.Context, stack, service string) (apitypes.ImageUpdate, error)
	Subscribe() (<-chan imageupdate.Event, func())
}

type updateInterval struct {
	IntervalSeconds *int `json:"intervalSeconds"`
}

type imageUpdateRequest struct {
	Services []struct {
		Service string `json:"service"`
		Tag     string `json:"tag"`
	} `json:"services"`
	AutoRollback *bool  `json:"autoRollback"`
	Hash         string `json:"hash"`
}

func (s *server) registerImageUpdateRoutes(mux *http.ServeMux) {
	route := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireSession(h)) }
	route("GET /api/updates", s.handleImageUpdates)
	route("GET /api/updates/settings", s.handleUpdateInterval)
	route("PUT /api/updates/settings", s.handleSetUpdateInterval)
	route("POST /api/updates/check", s.handleCheckImages)
	route("GET /api/stacks/{name}/updates", s.handleStackUpdates)
	route("POST /api/stacks/{name}/updates", s.handleUpdateImages)
	route("POST /api/stacks/{name}/updates/preview", s.handlePreviewImages)
	route("GET /api/stacks/{name}/services/{service}/changes", s.handleImageChanges)
	route("POST /api/stacks/{name}/services/{service}/rollback", s.handleRollbackImage)
	route("PUT /api/stacks/{name}/services/{service}/update-policy", s.handleUpdatePolicy)
	route("PUT /api/stacks/{name}/services/{service}/update-skip", s.handleSkipUpdate)
	route("DELETE /api/stacks/{name}/services/{service}/update-skip", s.handleUnskipUpdate)
}

func (s *server) writeImageUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *imageupdate.Refusal
	var bad *imageupdate.BadRequest
	switch {
	case errors.As(err, &refusal):
		writeError(w, http.StatusConflict, refusal.Msg)
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, bad.Msg)
	case errors.Is(err, imageupdate.ErrUnknownService):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		s.writeStackError(w, r, err)
	}
}

// writeUpdatesUnavailable answers a failed listing: a stack that does not
// exist is 404, anything else means the records cannot be read.
func (s *server) writeUpdatesUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, stacks.ErrStackNotFound) {
		s.writeStackError(w, r, err)
		return
	}
	s.opts.Logger.Error("image updates unavailable", "path", r.URL.Path, "err", err)
	writeError(w, http.StatusServiceUnavailable, "image updates are unavailable")
}

func (s *server) imageUpdates(ctx context.Context, stack string) (apitypes.ImageUpdates, error) {
	services, err := s.opts.ImageUpdates.List(ctx, stack)
	if err != nil {
		return apitypes.ImageUpdates{}, err
	}
	interval, last, next, err := s.opts.ImageUpdates.Schedule(ctx)
	if err != nil {
		return apitypes.ImageUpdates{}, err
	}
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	if services == nil {
		services = []apitypes.ImageUpdate{}
	}
	return apitypes.ImageUpdates{Checking: s.opts.ImageUpdates.Checking(), LastRunAt: at(last), NextRunAt: at(next),
		IntervalSeconds: interval, Services: services}, nil
}

func (s *server) handleImageUpdates(w http.ResponseWriter, r *http.Request) {
	out, err := s.imageUpdates(r.Context(), r.URL.Query().Get("stack"))
	if err != nil {
		s.writeUpdatesUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleStackUpdates(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// History first: it is what says whether the stack exists.
	history, err := s.opts.ImageUpdates.History(r.Context(), name)
	if err != nil {
		s.writeUpdatesUnavailable(w, r, err)
		return
	}
	out, err := s.imageUpdates(r.Context(), name)
	if err != nil {
		s.writeUpdatesUnavailable(w, r, err)
		return
	}
	if history == nil {
		history = []apitypes.ImageUpdateRun{}
	}
	writeJSON(w, http.StatusOK, apitypes.StackImageUpdates{ImageUpdates: out, History: history})
}

func (s *server) handleUpdateInterval(w http.ResponseWriter, r *http.Request) {
	interval, _, _, err := s.opts.ImageUpdates.Schedule(r.Context())
	if err != nil {
		s.writeUpdatesUnavailable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, updateInterval{&interval})
}

func (s *server) handleSetUpdateInterval(w http.ResponseWriter, r *http.Request) {
	// A setting of this server, which connected servers may not change.
	if s.usesPeerCredential(r) {
		writePeerForbidden(w)
		return
	}
	var req updateInterval
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.IntervalSeconds == nil {
		writeError(w, http.StatusBadRequest, "intervalSeconds is required")
		return
	}
	if err := s.opts.ImageUpdates.SetInterval(r.Context(), *req.IntervalSeconds); err != nil {
		s.writeImageUpdateError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (s *server) handleCheckImages(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stack string `json:"stack"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	// A running check is joined; either way one is under way.
	s.opts.ImageUpdates.CheckNow(req.Stack)
	writeJSON(w, http.StatusAccepted, map[string]bool{"checking": true})
}

func decodeUpdateRequest(w http.ResponseWriter, r *http.Request) (imageupdate.Request, bool) {
	var body imageUpdateRequest
	if !decodeJSON(w, r, &body) {
		return imageupdate.Request{}, false
	}
	req := imageupdate.Request{Stack: r.PathValue("name"), Hash: body.Hash,
		AutoRollback: body.AutoRollback == nil || *body.AutoRollback}
	for _, t := range body.Services {
		req.Services = append(req.Services, imageupdate.Target{Service: t.Service, Tag: t.Tag})
	}
	return req, true
}

func (s *server) writeImageOperation(w http.ResponseWriter, r *http.Request, op stacks.Operation, err error) {
	if err != nil {
		s.writeImageUpdateError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toOperation(op))
}

func (s *server) handleUpdateImages(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeUpdateRequest(w, r)
	if !ok {
		return
	}
	op, err := s.opts.ImageUpdates.Start(r.Context(), req)
	s.writeImageOperation(w, r, op, err)
}

func (s *server) handlePreviewImages(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeUpdateRequest(w, r)
	if !ok {
		return
	}
	content, hash, err := s.opts.ImageUpdates.Preview(r.Context(), req)
	if err != nil {
		s.writeImageUpdateError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": string(content), "hash": hash})
}

func (s *server) handleRollbackImage(w http.ResponseWriter, r *http.Request) {
	if !decodeJSON(w, r, &struct{}{}) {
		return
	}
	op, err := s.opts.ImageUpdates.Rollback(r.Context(), r.PathValue("name"), r.PathValue("service"))
	s.writeImageOperation(w, r, op, err)
}

func (s *server) handleImageChanges(w http.ResponseWriter, r *http.Request) {
	out, err := s.opts.ImageUpdates.Changes(r.Context(), r.PathValue("name"), r.PathValue("service"), r.URL.Query().Get("tag"))
	if err != nil {
		s.writeImageUpdateError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) writeImageUpdate(w http.ResponseWriter, r *http.Request, item apitypes.ImageUpdate, err error) {
	if err != nil {
		s.writeImageUpdateError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *server) handleUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Policy string `json:"policy"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	item, err := s.opts.ImageUpdates.SetPolicy(r.Context(), r.PathValue("name"), r.PathValue("service"), req.Policy)
	s.writeImageUpdate(w, r, item, err)
}

func (s *server) handleSkipUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Digest string `json:"digest"`
		Tag    string `json:"tag"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	item, err := s.opts.ImageUpdates.SetSkip(r.Context(), r.PathValue("name"), r.PathValue("service"), req.Digest, req.Tag)
	s.writeImageUpdate(w, r, item, err)
}

func (s *server) handleUnskipUpdate(w http.ResponseWriter, r *http.Request) {
	item, err := s.opts.ImageUpdates.ClearSkip(r.Context(), r.PathValue("name"), r.PathValue("service"))
	s.writeImageUpdate(w, r, item, err)
}
