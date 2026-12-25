package api

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/notify"
)

// notifyPace is the shortest time between two test or chat lookups of one
// session, so a session cannot send messages in volume.
const notifyPace = 5 * time.Second

// sessionPacer allows one action per session per interval.
type sessionPacer struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (p *sessionPacer) allow(session string, now time.Time, every time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = map[string]time.Time{}
	}
	for k, t := range p.last {
		if now.Sub(t) >= every {
			delete(p.last, k)
		}
	}
	if _, ok := p.last[session]; ok {
		return false
	}
	p.last[session] = now
	return true
}

var serviceNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (s *server) registerNotificationRoutes(mux *http.ServeMux) {
	route := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireSession(h)) }
	route("GET /api/notifications/channels", s.handleListChannels)
	route("POST /api/notifications/channels", s.handleCreateChannel)
	route("PUT /api/notifications/channels/{id}", s.handleUpdateChannel)
	route("DELETE /api/notifications/channels/{id}", s.handleDeleteChannel)
	route("POST /api/notifications/test", s.handleTestChannel)
	route("POST /api/notifications/telegram/chats", s.handleTelegramChats)
	route("GET /api/notifications/settings", s.handleGetNotifySettings)
	route("PUT /api/notifications/settings", s.handlePutNotifySettings)
	route("GET /api/notifications/rules", s.handleGlobalRules)
	route("PUT /api/notifications/rules/global/{kind}", s.handlePutRule)
	route("GET /api/notifications/status", s.handleNotifyStatus)
	if s.opts.Stacks == nil {
		return
	}
	route("GET /api/stacks/{name}/notifications", s.handleStackRules)
	route("PUT /api/stacks/{name}/notifications/{kind}", s.handlePutRule)
	route("DELETE /api/stacks/{name}/notifications/{kind}", s.handleDeleteRule)
	route("PUT /api/stacks/{name}/services/{service}/notifications/{kind}", s.handlePutRule)
	route("DELETE /api/stacks/{name}/services/{service}/notifications/{kind}", s.handleDeleteRule)
}

func (s *server) writeNotifyError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *notify.ValidationError
	var delivery *notify.DeliveryError
	switch {
	case errors.As(err, &validation):
		writeJSON(w, http.StatusUnprocessableEntity, fieldErrorBody{Error: validation.Error(), Fields: validation.Fields})
	case errors.Is(err, notify.ErrNotFound):
		writeError(w, http.StatusNotFound, "channel not found")
	case errors.As(err, &delivery):
		writeError(w, http.StatusBadGateway, delivery.Msg) // already redacted
	default:
		s.internalError(w, r, err)
	}
}

// reply writes body, or the error.
func (s *server) reply(w http.ResponseWriter, r *http.Request, status int, body any, err error) {
	if err != nil {
		s.writeNotifyError(w, r, err)
		return
	}
	writeJSON(w, status, body)
}

func channelID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "channel not found")
		return 0, false
	}
	return id, true
}

func (s *server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.opts.Notify.ListChannels(r.Context())
	s.reply(w, r, http.StatusOK, list, err)
}

func (s *server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var req apitypes.NotificationChannelRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	c, err := s.opts.Notify.CreateChannel(r.Context(), req)
	s.reply(w, r, http.StatusCreated, c, err)
}

func (s *server) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := channelID(w, r)
	var req apitypes.NotificationChannelRequest
	if !ok || !decodeJSON(w, r, &req) {
		return
	}
	c, err := s.opts.Notify.UpdateChannel(r.Context(), id, req)
	s.reply(w, r, http.StatusOK, c, err)
}

func (s *server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := channelID(w, r)
	if !ok {
		return
	}
	if err := s.opts.Notify.DeleteChannel(r.Context(), id); err != nil {
		s.writeNotifyError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// paced refuses a session that sent or looked something up moments ago.
func (s *server) paced(w http.ResponseWriter, r *http.Request) bool {
	session, _ := sessionToken(r)
	if s.notifyLimit.allow(session, s.opts.Now(), notifyPace) {
		return false
	}
	writeError(w, http.StatusTooManyRequests, "wait a few seconds before trying again")
	return true
}

func (s *server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	var req apitypes.NotificationTestRequest
	if !decodeJSON(w, r, &req) || s.paced(w, r) {
		return
	}
	err := s.opts.Notify.TestChannel(r.Context(), req)
	s.reply(w, r, http.StatusOK, apitypes.NotificationTestResult{OK: true}, err)
}

func (s *server) handleTelegramChats(w http.ResponseWriter, r *http.Request) {
	var req apitypes.NotificationChatsRequest
	if !decodeJSON(w, r, &req) || s.paced(w, r) {
		return
	}
	chats, err := s.opts.Notify.TelegramChats(r.Context(), req)
	s.reply(w, r, http.StatusOK, chats, err)
}

func (s *server) handleGetNotifySettings(w http.ResponseWriter, r *http.Request) {
	v, err := s.opts.Notify.PublicURL(r.Context())
	s.reply(w, r, http.StatusOK, apitypes.NotificationSettings{PublicURL: v}, err)
}

func (s *server) handlePutNotifySettings(w http.ResponseWriter, r *http.Request) {
	var req apitypes.NotificationSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	v, err := s.opts.Notify.SetPublicURL(r.Context(), req.PublicURL)
	s.reply(w, r, http.StatusOK, apitypes.NotificationSettings{PublicURL: v}, err)
}

func (s *server) handleGlobalRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.opts.Notify.GlobalRules(r.Context())
	s.reply(w, r, http.StatusOK, rules, err)
}

func (s *server) handleNotifyStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.opts.Notify.Status(r.Context())
	s.reply(w, r, http.StatusOK, st, err)
}

// ruleScope reads the level, stack and service of a rule route, checking that
// the stack exists.
func (s *server) ruleScope(w http.ResponseWriter, r *http.Request) (notify.Scope, bool) {
	name, service := r.PathValue("name"), r.PathValue("service")
	if name == "" {
		return notify.Scope{Level: notify.LevelGlobal}, true
	}
	if _, err := s.opts.Stacks.Get(r.Context(), name); err != nil {
		s.writeStackError(w, r, err)
		return notify.Scope{}, false
	}
	if service == "" {
		return notify.Scope{Level: notify.LevelStack, Stack: name}, true
	}
	if !serviceNamePattern.MatchString(service) {
		writeError(w, http.StatusNotFound, "service not found")
		return notify.Scope{}, false
	}
	return notify.Scope{Level: notify.LevelService, Stack: name, Service: service}, true
}

func (s *server) handlePutRule(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.ruleScope(w, r)
	var fields apitypes.NotificationRuleFields
	if !ok || !decodeJSON(w, r, &fields) {
		return
	}
	kind := notify.Kind(r.PathValue("kind"))
	if err := s.opts.Notify.SetRule(r.Context(), scope, kind, fields); err != nil {
		s.writeNotifyError(w, r, err)
		return
	}
	cell, err := s.opts.Notify.Cell(r.Context(), scope, kind)
	s.reply(w, r, http.StatusOK, cell, err)
}

func (s *server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.ruleScope(w, r)
	if !ok {
		return
	}
	err := s.opts.Notify.SetRule(r.Context(), scope, notify.Kind(r.PathValue("kind")), apitypes.NotificationRuleFields{})
	if err != nil {
		s.writeNotifyError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleStackRules(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	detail, err := s.opts.Stacks.Get(r.Context(), name)
	if err != nil {
		s.writeStackError(w, r, err)
		return
	}
	services := make([]string, 0, len(detail.Services))
	for _, svc := range detail.Services {
		services = append(services, svc.Name)
	}
	out, err := s.opts.Notify.StackRules(r.Context(), name, services, detail.ParseError == "")
	s.reply(w, r, http.StatusOK, out, err)
}
