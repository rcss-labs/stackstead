package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/api"
	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/imageupdate"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

type fakeImageUpdates struct {
	calls    []string
	err      error
	request  imageupdate.Request
	interval int
	events   chan imageupdate.Event
}

func (f *fakeImageUpdates) call(parts ...string) { f.calls = append(f.calls, strings.Join(parts, " ")) }

func (f *fakeImageUpdates) item(stack, service string) apitypes.ImageUpdate {
	return apitypes.ImageUpdate{Stack: stack, Service: service, Status: "update_available",
		Current:   &apitypes.ImageSide{Digest: "sha256:a", Title: "T", URL: "https://x", Documentation: "https://d"},
		Available: &apitypes.ImageSide{Digest: "sha256:b"}}
}
func (f *fakeImageUpdates) List(_ context.Context, stack string) ([]apitypes.ImageUpdate, error) {
	f.call("list", stack)
	if f.err != nil {
		return nil, f.err
	}
	return []apitypes.ImageUpdate{f.item("media", "web")}, nil
}
func (f *fakeImageUpdates) History(_ context.Context, stack string) ([]apitypes.ImageUpdateRun, error) {
	return []apitypes.ImageUpdateRun{{OpID: "op1", Items: []apitypes.ImageUpdateItem{}}}, f.err
}
func (f *fakeImageUpdates) Schedule(context.Context) (int, time.Time, time.Time, error) {
	return f.interval, time.Time{}, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), nil
}
func (f *fakeImageUpdates) Checking() bool { return true }
func (f *fakeImageUpdates) CheckNow(stack string) bool {
	f.call("check", stack)
	return false // joined the running one
}
func (f *fakeImageUpdates) Changes(_ context.Context, stack, service, tag string) (apitypes.ImageChanges, error) {
	f.call("changes", stack, service, tag)
	return apitypes.ImageChanges{ImageSide: apitypes.ImageSide{Digest: "sha256:c", Version: "2"}, ReleaseURL: "https://r"}, f.err
}
func (f *fakeImageUpdates) op(action string) (stacks.Operation, error) {
	return stacks.Operation{ID: "op1", Stack: "media", Action: action, State: stacks.OpRunning, ExitCode: -1}, f.err
}
func (f *fakeImageUpdates) Start(_ context.Context, req imageupdate.Request) (stacks.Operation, error) {
	f.request = req
	f.call("update", req.Stack)
	return f.op("update")
}
func (f *fakeImageUpdates) Preview(_ context.Context, req imageupdate.Request) ([]byte, string, error) {
	f.request = req
	return []byte("services: {}\n"), req.Hash, f.err
}
func (f *fakeImageUpdates) Rollback(_ context.Context, stack, service string) (stacks.Operation, error) {
	f.call("rollback", stack, service)
	return f.op("rollback")
}
func (f *fakeImageUpdates) SetPolicy(_ context.Context, stack, service, policy string) (apitypes.ImageUpdate, error) {
	f.call("policy", stack, service, policy)
	if policy != "off" {
		return apitypes.ImageUpdate{}, &imageupdate.BadRequest{Msg: "policy must be off, notify or manual"}
	}
	return f.item(stack, service), f.err
}
func (f *fakeImageUpdates) SetSkip(_ context.Context, stack, service, digest, tag string) (apitypes.ImageUpdate, error) {
	f.call("skip", stack, service, digest, tag)
	return f.item(stack, service), f.err
}
func (f *fakeImageUpdates) ClearSkip(_ context.Context, stack, service string) (apitypes.ImageUpdate, error) {
	f.call("unskip", stack, service)
	return f.item(stack, service), f.err
}
func (f *fakeImageUpdates) SetInterval(_ context.Context, seconds int) error {
	if seconds == 1 {
		return &imageupdate.BadRequest{Msg: "intervalSeconds must be 0 or between 3600 and 604800"}
	}
	f.interval = seconds
	return f.err
}
func (f *fakeImageUpdates) Subscribe() (<-chan imageupdate.Event, func()) { return f.events, func() {} }

func imageUpdatesEnv(t *testing.T, f *fakeImageUpdates) (*testEnv, func(method, path, body string) (int, string)) {
	t.Helper()
	env := newEnvWith(t, "", func(o *api.Options) { o.ImageUpdates = f })
	env.createAdmin(t)
	cookie := env.login(t)
	return env, func(method, path, body string) (int, string) {
		t.Helper()
		rec := env.do(t, method, path, body, func(r *http.Request) { r.AddCookie(cookie) })
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
}

var imageUpdateRoutes = [][3]string{
	{"GET", "/api/updates", ""},
	{"GET", "/api/updates/settings", ""},
	{"PUT", "/api/updates/settings", `{"intervalSeconds":0}`},
	{"POST", "/api/updates/check", `{}`},
	{"GET", "/api/stacks/media/updates", ""},
	{"POST", "/api/stacks/media/updates", `{}`},
	{"POST", "/api/stacks/media/updates/preview", `{}`},
	{"GET", "/api/stacks/media/services/web/changes?tag=2", ""},
	{"POST", "/api/stacks/media/services/web/rollback", `{}`},
	{"PUT", "/api/stacks/media/services/web/update-policy", `{"policy":"off"}`},
	{"PUT", "/api/stacks/media/services/web/update-skip", `{"tag":"2"}`},
	{"DELETE", "/api/stacks/media/services/web/update-skip", ""},
}

func TestImageUpdateRoutesNeedASession(t *testing.T) {
	f := &fakeImageUpdates{}
	env, _ := imageUpdatesEnv(t, f)
	for _, r := range imageUpdateRoutes {
		if rec := env.do(t, r[0], r[1], r[2]); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d", r[0], r[1], rec.Code)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls without a session: %v", f.calls)
	}
}

func TestImageUpdateShapes(t *testing.T) {
	f := &fakeImageUpdates{interval: 21600}
	_, do := imageUpdatesEnv(t, f)

	code, body := do("GET", "/api/updates?stack=media", "")
	var list map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 {
		t.Fatalf("list = %d %s", code, body)
	}
	if list["checking"] != true || list["lastRunAt"] != nil || list["nextRunAt"] != "2026-01-02T00:00:00Z" || list["intervalSeconds"] != 21600.0 {
		t.Errorf("list = %s", body)
	}
	item := list["services"].([]any)[0].(map[string]any)
	current := item["current"].(map[string]any)
	if current["title"] != "T" || current["url"] != "https://x" || current["documentation"] != "https://d" {
		t.Errorf("current = %v", current)
	}
	for _, key := range []string{"healthTimeoutSeconds", "hasHealthcheck", "lastRun"} {
		if v, ok := item[key]; !ok || v != nil {
			t.Errorf("%s = %v (present %v), want null", key, v, ok)
		}
	}

	if _, body := do("GET", "/api/stacks/media/updates", ""); !strings.Contains(body, `"history":[{"opId":"op1"`) || !strings.Contains(body, `"services":[`) {
		t.Errorf("stack updates = %s", body)
	}
	_, body = do("GET", "/api/stacks/media/services/web/changes?tag=2", "")
	if body != `{"digest":"sha256:c","version":"2","revision":"","releaseUrl":"https://r"}` {
		t.Errorf("changes = %s", body)
	}
	if code, body := do("POST", "/api/updates/check", `{"stack":"media"}`); code != 202 || body != `{"checking":true}` {
		t.Errorf("check = %d %s", code, body)
	}
	if code, body := do("GET", "/api/updates/settings", ""); code != 200 || body != `{"intervalSeconds":21600}` {
		t.Errorf("settings = %d %s", code, body)
	}
	if code, body := do("PUT", "/api/updates/settings", `{"intervalSeconds":0}`); code != 200 || body != `{"intervalSeconds":0}` || f.interval != 0 {
		t.Errorf("put settings = %d %s", code, body)
	}
	for _, body := range []string{`{}`, `{"intervalSeconds":1}`} {
		if code, _ := do("PUT", "/api/updates/settings", body); code != 400 {
			t.Errorf("settings %s = %d", body, code)
		}
	}
	code, body = do("POST", "/api/stacks/media/updates/preview", `{"services":[{"service":"web","tag":"2"}],"autoRollback":true,"hash":"h"}`)
	if code != 200 || body != `{"content":"services: {}\n","hash":"h"}` {
		t.Errorf("preview = %d %s", code, body)
	}
	for _, r := range [][3]string{
		{"PUT", "/api/stacks/media/services/web/update-policy", `{"policy":"off"}`},
		{"PUT", "/api/stacks/media/services/web/update-skip", `{"digest":"sha256:b"}`},
		{"DELETE", "/api/stacks/media/services/web/update-skip", ""},
	} {
		if code, body := do(r[0], r[1], r[2]); code != 200 || !strings.Contains(body, `"service":"web"`) {
			t.Errorf("%s %s = %d %s", r[0], r[1], code, body)
		}
	}
	if code, _ := do("PUT", "/api/stacks/media/services/web/update-policy", `{"policy":"auto"}`); code != 400 {
		t.Errorf("bad policy = %d", code)
	}
}

func TestImageUpdateStartDefaultsToAutoRollback(t *testing.T) {
	f := &fakeImageUpdates{}
	_, do := imageUpdatesEnv(t, f)
	code, body := do("POST", "/api/stacks/media/updates", `{}`)
	if code != 202 || !strings.Contains(body, `"action":"update"`) || !f.request.AutoRollback || len(f.request.Services) != 0 || f.request.Stack != "media" {
		t.Errorf("update = %d %s %+v", code, body, f.request)
	}
	do("POST", "/api/stacks/media/updates", `{"autoRollback":false,"hash":"h","services":[{"service":"web","tag":"2"}]}`)
	want := imageupdate.Target{Service: "web", Tag: "2"}
	if f.request.AutoRollback || f.request.Hash != "h" || len(f.request.Services) != 1 || f.request.Services[0] != want {
		t.Errorf("request = %+v", f.request)
	}
	if code, body := do("POST", "/api/stacks/media/services/web/rollback", `{}`); code != 202 || !strings.Contains(body, `"action":"rollback"`) {
		t.Errorf("rollback = %d %s", code, body)
	}
}

func TestImageUpdateRefusalCodes(t *testing.T) {
	f := &fakeImageUpdates{}
	_, do := imageUpdatesEnv(t, f)
	for code, err := range map[int]error{
		400: &imageupdate.BadRequest{Msg: "bad"},
		404: imageupdate.ErrUnknownService,
		409: &imageupdate.Refusal{Msg: "policy is notify"},
		503: engine.ErrUnavailable,
	} {
		f.err = err
		for _, path := range []string{"/api/stacks/media/updates", "/api/stacks/media/updates/preview", "/api/stacks/media/services/web/rollback"} {
			if got, body := do("POST", path, `{}`); got != code {
				t.Errorf("%s with %v = %d %s, want %d", path, err, got, body, code)
			}
		}
	}
	for code, err := range map[int]error{404: stacks.ErrStackNotFound, 409: stacks.ErrBusy} {
		f.err = err
		if got, _ := do("POST", "/api/stacks/media/updates", `{}`); got != code {
			t.Errorf("%v = %d", err, got)
		}
	}
	f.err = composefile.ErrConflict
	if got, _ := do("POST", "/api/stacks/media/updates", `{}`); got != 409 {
		t.Errorf("stale hash = %d", got)
	}
	f.err = errors.New("database is locked")
	if got, body := do("GET", "/api/updates", ""); got != 503 || strings.Contains(body, "locked") {
		t.Errorf("db down = %d %s", got, body)
	}
}

func TestMutatingImageUpdateRoutesRequireJSON(t *testing.T) {
	f := &fakeImageUpdates{}
	_, do := imageUpdatesEnv(t, f)
	for _, r := range imageUpdateRoutes {
		if r[0] == "GET" || r[0] == "DELETE" {
			continue
		}
		if code, _ := do(r[0], r[1], ""); code != 415 {
			t.Errorf("%s %s without a body = %d", r[0], r[1], code)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestPeersMayNotChangeTheCheckInterval(t *testing.T) {
	f := &fakeImageUpdates{interval: 3600}
	env := newPeerEnv(t)
	env.addPeer(t, "peer-a", "a", "ssp_good", "active")
	handler := newEnvWith(t, "", func(o *api.Options) { o.ImageUpdates, o.Peers = f, env.svc })
	rec := handler.do(t, "PUT", "/api/updates/settings", `{"intervalSeconds":0}`, peerReq("ssp_good", "")...)
	if rec.Code != http.StatusForbidden || f.interval != 3600 {
		t.Errorf("put = %d %s", rec.Code, rec.Body)
	}
	if rec := handler.do(t, "GET", "/api/updates/settings", "", peerReq("ssp_good", "")...); rec.Code != 200 {
		t.Errorf("get = %d %s", rec.Code, rec.Body)
	}
}

func TestEventsCarryImageUpdates(t *testing.T) {
	f := &fakeImageUpdates{events: make(chan imageupdate.Event, 1)}
	env, cookie := newObserveEnvWith(t, &fakeObserve{}, newFakeStacks(), func(o *api.Options) { o.ImageUpdates = f })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, events := openSSE(t, env, cookie, ctx, "/api/events")
	f.events <- imageupdate.Event{Checking: true, Seq: 4}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.name == "updates" {
				if ev.data != `{"checking":true,"seq":4}` {
					t.Errorf("data = %s", ev.data)
				}
				return
			}
		case <-deadline:
			t.Fatal("no updates event")
		}
	}
}
