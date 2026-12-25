package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/api"
	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/notify"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/store"
)

const (
	ntToken  = "123456:FAKE-bot-token-wxyz"
	ntHook   = "/services/FAKEPATHTOKEN"
	ntSign   = "fake-signing-secret-0001"
	ntHeader = "Bearer fake-header-value-9876"
)

type noAlerts struct{}

func (noAlerts) Alerts(context.Context) ([]alerts.Alert, error) { return nil, nil }
func (noAlerts) Invalidate()                                    {}
func (noAlerts) AssumeDiskLow(string)                           {}

type ntEnv struct {
	*testEnv
	cookie   *http.Cookie
	stacks   *fakeStacks
	clock    *fakeClock
	receiver string // answers Telegram and webhook requests
	bodies   []string
}

func newNotifyEnv(t *testing.T) *ntEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "notify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// The receiver fails for a chat named @broken, echoing the request path.
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_, _ = io.WriteString(w, `{"ok":true,"result":[{"message":{"chat":{"id":7,"type":"private","first_name":"Ann"}}}]}`)
		case strings.Contains(string(b), "@broken"):
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": "Bad Request: chat not found " + r.URL.Path})
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(receiver.Close)
	clock := &fakeClock{now: summaryNow}
	svc := notify.New(notify.Deps{
		Store: notify.NewStore(db), Alerts: noAlerts{}, Connected: func() bool { return true },
		TelegramBaseURL: receiver.URL, Version: "1.2.3", Logger: slog.New(slog.DiscardHandler),
	})
	fake := newFakeStacks()
	env := newEnvWith(t, "", func(o *api.Options) {
		o.Stacks, o.Operations, o.FSRoots, o.Status = fake, fakeOps{fake}, fake.roots, fake.status
		o.Notify, o.Now = svc, clock.Now
	})
	env.createAdmin(t)
	return &ntEnv{testEnv: env, cookie: env.login(t), stacks: fake, clock: clock, receiver: receiver.URL}
}

// call sends a signed-in request, checks the status and records the body.
func (e *ntEnv) call(t *testing.T, method, path, body string, status int) string {
	t.Helper()
	rec := e.do(t, method, path, body, withCookie(e.cookie))
	if rec.Code != status {
		t.Fatalf("%s %s %s = %d, want %d (%s)", method, path, body, rec.Code, status, rec.Body)
	}
	e.bodies = append(e.bodies, rec.Body.String())
	return rec.Body.String()
}

func (e *ntEnv) field(t *testing.T, method, path, body, field string) {
	t.Helper()
	var got struct {
		Error  string                `json:"error"`
		Fields []apitypes.FieldError `json:"fields"`
	}
	raw := e.call(t, method, path, body, 422)
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Error == "" || len(got.Fields) == 0 || got.Fields[0].Field != field {
		t.Fatalf("%s %s %s: %s, want an error on %q", method, path, body, raw, field)
	}
}

func (e *ntEnv) telegram(name string) string {
	return fmt.Sprintf(`{"name":%q,"type":"telegram","enabled":true,"minSeverity":"warning","config":{"chatId":"42"},"secrets":{"botToken":%q}}`, name, ntToken)
}

func (e *ntEnv) webhook() string {
	return fmt.Sprintf(`{"name":"hook","type":"webhook","enabled":true,"minSeverity":"info","config":{"headers":["Authorization"]},
		"secrets":{"url":%q,"signingSecret":%q,"headers":{"Authorization":%q}}}`, e.receiver+ntHook, ntSign, ntHeader)
}

func TestNotificationRoutesRequireSession(t *testing.T) {
	env := newNotifyEnv(t)
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/notifications/channels"}, {"POST", "/api/notifications/channels"},
		{"PUT", "/api/notifications/channels/1"}, {"DELETE", "/api/notifications/channels/1"},
		{"POST", "/api/notifications/test"}, {"POST", "/api/notifications/telegram/chats"},
		{"GET", "/api/notifications/settings"}, {"PUT", "/api/notifications/settings"},
		{"GET", "/api/notifications/rules"}, {"PUT", "/api/notifications/rules/global/unhealthy"},
		{"GET", "/api/notifications/status"}, {"GET", "/api/stacks/web/notifications"},
		{"PUT", "/api/stacks/web/notifications/unhealthy"}, {"DELETE", "/api/stacks/web/notifications/unhealthy"},
		{"PUT", "/api/stacks/web/services/app/notifications/unhealthy"},
		{"DELETE", "/api/stacks/web/services/app/notifications/unhealthy"},
	} {
		if rec := env.do(t, rt.method, rt.path, "{}"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without session = %d, want 401", rt.method, rt.path, rec.Code)
		}
	}
}

func TestNotificationChannels(t *testing.T) {
	env := newNotifyEnv(t)
	const base = "/api/notifications/channels"
	if got := env.call(t, "GET", base, "", 200); strings.TrimSpace(got) != "[]" {
		t.Fatalf("empty list = %s", got)
	}
	var tg map[string]any
	_ = json.Unmarshal([]byte(env.call(t, "POST", base, env.telegram("phone"), 201)), &tg)
	if _, ok := tg["id"].(float64); !ok {
		t.Errorf("id = %#v, want a number", tg["id"])
	}
	for _, k := range []string{"lastOkAt", "lastErrorAt", "lastError", "failingSince"} {
		if v, ok := tg[k]; !ok || v != nil {
			t.Errorf("%s = %#v, want null", k, v)
		}
	}
	if got := fmt.Sprint(tg["secrets"]); got != "map[botToken:map[configured:true hint:…wxyz]]" {
		t.Errorf("secrets = %s", got)
	}
	hook := env.call(t, "POST", base, env.webhook(), 201)
	var view apitypes.NotificationChannel
	_ = json.Unmarshal([]byte(hook), &view)
	if view.ID != 2 || view.Secrets.URL == nil || !view.Secrets.URL.Configured || view.Secrets.SigningSecret.Hint != "…0001" ||
		view.Secrets.Headers["Authorization"].Hint != "…9876" || view.Config.Headers[0] != "Authorization" {
		t.Fatalf("webhook view = %s", hook)
	}

	// An empty secrets object keeps everything.
	got := env.call(t, "PUT", base+"/2", `{"name":"hook2","type":"webhook","enabled":false,"minSeverity":"danger","config":{"headers":["Authorization"]},"secrets":{}}`, 200)
	_ = json.Unmarshal([]byte(got), &view)
	if view.Name != "hook2" || view.Enabled || !view.Secrets.SigningSecret.Configured || view.Secrets.Headers["Authorization"].Hint != "…9876" {
		t.Fatalf("after keep = %s", got)
	}
	// "" clears an optional secret; a header left out of config is dropped.
	view = apitypes.NotificationChannel{}
	got = env.call(t, "PUT", base+"/2", `{"name":"hook2","type":"webhook","enabled":true,"minSeverity":"danger","config":{"headers":[]},"secrets":{"signingSecret":""}}`, 200)
	_ = json.Unmarshal([]byte(got), &view)
	if view.Secrets.SigningSecret.Configured || len(view.Secrets.Headers) != 0 || !view.Secrets.URL.Configured {
		t.Fatalf("after clear = %s", got)
	}

	env.field(t, "PUT", base+"/1", `{"name":"phone","type":"telegram","enabled":true,"minSeverity":"info","config":{"chatId":"42"},"secrets":{"botToken":""}}`, "secrets.botToken")
	env.field(t, "PUT", base+"/1", `{"name":"phone","type":"webhook","enabled":true,"config":{},"secrets":{"url":"http://lan/x"}}`, "type")
	env.call(t, "PUT", base+"/99", env.telegram("x"), 404)
	env.call(t, "DELETE", base+"/99", "", 404)
	env.call(t, "DELETE", base+"/1", "", 204)
	if list := env.call(t, "GET", base, "", 200); strings.Contains(list, `"phone"`) {
		t.Errorf("deleted channel listed: %s", list)
	}
}

func TestNotificationChannelValidation(t *testing.T) {
	env := newNotifyEnv(t)
	const base = "/api/notifications/channels"
	tg := func(name, chat, token, sev string) string {
		return fmt.Sprintf(`{"name":%q,"type":"telegram","enabled":true,"minSeverity":%q,"config":{"chatId":%q},"secrets":{"botToken":%q}}`, name, sev, chat, token)
	}
	hook := func(url, sign, headers, values string) string {
		return fmt.Sprintf(`{"name":"h","type":"webhook","enabled":true,"config":{"headers":[%s]},"secrets":{"url":%q,"signingSecret":%q,"headers":{%s}}}`, headers, url, sign, values)
	}
	for _, tc := range []struct{ body, field string }{
		{`{"name":"x","type":"email","config":{},"secrets":{}}`, "type"},
		{tg("", "42", ntToken, ""), "name"},
		{tg(strings.Repeat("n", 41), "42", ntToken, ""), "name"},
		{tg("x", "42", ntToken, "loud"), "minSeverity"},
		{tg("x", "not a chat", ntToken, ""), "config.chatId"},
		{tg("x", "42", "", ""), "secrets.botToken"},
		{tg("x", "42", "../../x", ""), "secrets.botToken"},
		{hook("", "", "", ""), "secrets.url"},
		{hook("ftp://lan/x", "", "", ""), "secrets.url"},
		{hook("http://lan/x", "short", "", ""), "secrets.signingSecret"},
		{hook("http://lan/x", "", `"Host"`, `"Host":"a"`), "config.headers"},
		{hook("http://lan/x", "", `"X-Stackstead-Signature"`, `"X-Stackstead-Signature":"a"`), "config.headers"},
		{hook("http://lan/x", "", `"bad name"`, `"bad name":"a"`), "config.headers"},
		{hook("http://lan/x", "", `"a","b","c","d","e","f"`, ""), "config.headers"},
		{hook("http://lan/x", "", `"A"`, ""), "secrets.headers.A"},
		{hook("http://lan/x", "", `"A"`, `"A":"v\r\nInjected: 1"`), "secrets.headers.A"},
		{hook("http://lan/x", "", "", `"B":"v"`), "secrets.headers.B"},
	} {
		env.field(t, "POST", base, tc.body, tc.field)
	}
	env.call(t, "POST", base, env.telegram("phone"), 201)
	env.field(t, "POST", base, env.telegram("phone"), "name")
	for i := range 19 {
		env.call(t, "POST", base, env.telegram(fmt.Sprintf("c%d", i)), 201)
	}
	env.field(t, "POST", base, env.telegram("last"), "channels")
}

func TestNotificationTestAndChats(t *testing.T) {
	env := newNotifyEnv(t)
	const test, chats = "/api/notifications/test", "/api/notifications/telegram/chats"
	env.call(t, "POST", "/api/notifications/channels", env.telegram("phone"), 201)
	saved := `{"channelId":1,"type":"telegram","config":{"chatId":"42"},"secrets":{}}`
	if got := env.call(t, "POST", test, saved, 200); strings.TrimSpace(got) != `{"ok":true}` {
		t.Fatalf("test = %s", got)
	}
	env.call(t, "POST", test, saved, 429)
	env.call(t, "POST", chats, `{"channelId":1}`, 429) // the limit is shared
	env.clock.Advance(5e9)
	if got := env.call(t, "POST", chats, `{"channelId":1}`, 200); strings.TrimSpace(got) != `[{"id":7,"type":"private","title":"Ann"}]` {
		t.Fatalf("chats = %s", got)
	}
	env.clock.Advance(5e9)
	got := env.call(t, "POST", test, `{"channelId":1,"type":"telegram","config":{"chatId":"@broken"},"secrets":{}}`, 502)
	if !strings.Contains(got, "chat not found") || !strings.Contains(got, "[redacted]") || strings.Contains(got, "FAKE") {
		t.Fatalf("502 = %s", got)
	}
	env.clock.Advance(5e9)
	env.call(t, "POST", chats, fmt.Sprintf(`{"botToken":%q}`, ntToken), 200)
	env.clock.Advance(5e9)
	env.field(t, "POST", test, `{"type":"telegram","config":{"chatId":"42"},"secrets":{}}`, "secrets.botToken")
	env.clock.Advance(5e9)
	env.field(t, "POST", chats, `{}`, "botToken")
	env.clock.Advance(5e9)
	env.call(t, "POST", test, `{"channelId":9,"type":"telegram","config":{"chatId":"42"},"secrets":{}}`, 404)

	status := env.call(t, "GET", "/api/notifications/status", "", 200)
	var st apitypes.NotificationStatus
	_ = json.Unmarshal([]byte(status), &st)
	if !st.Enabled || len(st.Channels) != 1 || len(st.Recent) != 2 || st.Recent[0].OK || st.Recent[1].ChannelID != 1 {
		t.Fatalf("status = %s", status)
	}
}

// Whoever points a saved webhook at another server must not receive the stored
// signing secret and header values there.
func TestWebhookSecretsDoNotFollowToAnotherServer(t *testing.T) {
	env := newNotifyEnv(t)
	leaked := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked++ }))
	defer other.Close()
	env.call(t, "POST", "/api/notifications/channels", env.webhook(), 201)
	const save, test = "/api/notifications/channels/1", "/api/notifications/test"
	body := func(url, secrets string) string {
		return fmt.Sprintf(`{"channelId":1,"name":"hook","type":"webhook","config":{"headers":["Authorization"]},"secrets":{"url":%q%s}}`, url, secrets)
	}
	// The save route has no channelId.
	put := func(b string) string { return strings.Replace(b, `"channelId":1,`, "", 1) }
	port := strings.TrimPrefix(env.receiver, "http://127.0.0.1")
	for _, url := range []string{other.URL + ntHook, "https://127.0.0.1" + port + ntHook, "http://localhost" + port + ntHook} {
		for _, rt := range []struct{ method, path, body string }{{"PUT", save, put(body(url, ""))}, {"POST", test, body(url, "")}} {
			env.clock.Advance(5e9)
			raw := env.call(t, rt.method, rt.path, rt.body, 422)
			var got struct{ Fields []apitypes.FieldError }
			_ = json.Unmarshal([]byte(raw), &got)
			if len(got.Fields) != 2 || got.Fields[0].Field != "secrets.signingSecret" || got.Fields[1].Field != "secrets.headers.Authorization" ||
				!strings.Contains(got.Fields[0].Message, "enter it again") {
				t.Errorf("%s to %s: %s", rt.path, url, raw)
			}
		}
	}
	if leaked != 0 {
		t.Fatal("the other server received a request")
	}
	// Another path on the same server keeps them; new or cleared ones are fine.
	env.call(t, "PUT", save, put(body(strings.ToUpper(env.receiver[:4])+env.receiver[4:]+"/other", "")), 200)
	env.call(t, "PUT", save, put(body(other.URL, `,"signingSecret":"","headers":{"Authorization":"new"}`)), 200)
}

func TestNotificationResponsesHaveNoSecrets(t *testing.T) {
	env := newNotifyEnv(t)
	env.call(t, "POST", "/api/notifications/channels", env.telegram("phone"), 201)
	env.call(t, "POST", "/api/notifications/channels", env.webhook(), 201)
	env.call(t, "PUT", "/api/notifications/channels/2", env.webhook(), 200)
	env.call(t, "POST", "/api/notifications/test", `{"channelId":1,"type":"telegram","config":{"chatId":"@broken"},"secrets":{}}`, 502)
	for _, path := range []string{"/api/notifications/channels", "/api/notifications/status", "/api/notifications/rules", "/api/notifications/settings"} {
		env.call(t, "GET", path, "", 200)
	}
	all := strings.Join(env.bodies, "\n")
	for _, s := range []string{ntToken, "FAKE-bot", "FAKEPATHTOKEN", ntSign, ntHeader} {
		if strings.Contains(all, s) {
			t.Errorf("%q appears in a response", s)
		}
	}
}

func TestNotificationSettings(t *testing.T) {
	env := newNotifyEnv(t)
	const path = "/api/notifications/settings"
	if got := env.call(t, "PUT", path, `{"publicUrl":"https://dash.lan/s/"}`, 200); strings.TrimSpace(got) != `{"publicUrl":"https://dash.lan/s"}` {
		t.Fatalf("put = %s", got)
	}
	for _, bad := range []string{"dash.lan", "ftp://x", "https://u:p@dash.lan", "https://dash.lan?x=1", "https://dash.lan#f"} {
		env.field(t, "PUT", path, fmt.Sprintf(`{"publicUrl":%q}`, bad), "publicUrl")
	}
	env.call(t, "PUT", path, `{"publicUrl":""}`, 200)
	if got := env.call(t, "GET", path, "", 200); strings.TrimSpace(got) != `{"publicUrl":""}` {
		t.Fatalf("get = %s", got)
	}
}

func TestNotificationGlobalRules(t *testing.T) {
	env := newNotifyEnv(t)
	const rules, unhealthy = "/api/notifications/rules", "/api/notifications/rules/global/unhealthy"
	read := func() (out apitypes.NotificationRules) {
		t.Helper()
		if err := json.Unmarshal([]byte(env.call(t, "GET", rules, "", 200)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	env.call(t, "PUT", unhealthy, `{"graceSeconds":30,"flapCount":6}`, 200)
	got := read()
	d := got.Defaults["unhealthy"]
	if d.GraceSeconds != 120 || d.FlapCount != 4 || d.Source["graceSeconds"] != "default" || len(got.Defaults) != 9 {
		t.Fatalf("defaults must be the built-in values: %+v", d)
	}
	if raw, _ := json.Marshal(got.Global); string(raw) != `{"unhealthy":{"graceSeconds":30,"flapCount":6}}` {
		t.Fatalf("global = %s", raw)
	}
	// PUT replaces the row; null and omitted inherit.
	env.call(t, "PUT", unhealthy, `{"enabled":false,"graceSeconds":null}`, 200)
	if raw, _ := json.Marshal(read().Global); string(raw) != `{"unhealthy":{"enabled":false}}` {
		t.Fatalf("global = %s", raw)
	}
	env.call(t, "PUT", unhealthy, `{}`, 200)
	if raw, _ := json.Marshal(read().Global); string(raw) != `{}` {
		t.Fatalf("after reset = %s", raw)
	}
	for _, kind := range []string{"backup_failed", "backup_partial"} {
		if g := read().Defaults[kind]; g.GraceSeconds != 0 || !g.Enabled || g.Source["graceSeconds"] != "default" {
			t.Errorf("%s defaults = %+v", kind, g)
		}
		env.call(t, "PUT", rules+"/global/"+kind, `{"graceSeconds":5,"recoveryHoldSeconds":6,"flapCount":7,"flapWindowSeconds":600}`, 200)
	}
	env.call(t, "PUT", rules+"/global/op_failed", `{"enabled":false}`, 200)
	for field, body := range map[string]string{
		"graceSeconds": `{"graceSeconds":0}`, "recoveryHoldSeconds": `{"recoveryHoldSeconds":1}`,
		"flapCount": `{"flapCount":4}`, "flapWindowSeconds": `{"flapWindowSeconds":600}`, "restartThreshold": `{"restartThreshold":3}`,
	} {
		env.field(t, "PUT", rules+"/global/op_failed", body, field)
	}
	env.field(t, "PUT", rules+"/global/check_down", `{}`, "kind")
}

func TestNotificationStackRules(t *testing.T) {
	env := newNotifyEnv(t)
	const base = "/api/stacks/web"
	env.call(t, "PUT", base+"/notifications/unhealthy", `{"graceSeconds":10}`, 200)
	env.call(t, "PUT", base+"/services/app/notifications/restart_loop", `{"restartThreshold":9}`, 200)
	env.call(t, "PUT", base+"/services/old/notifications/unhealthy", `{"enabled":false}`, 200)
	read := func() (out apitypes.StackNotifications) {
		t.Helper()
		if err := json.Unmarshal([]byte(env.call(t, "GET", base+"/notifications", "", 200)), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := read()
	if len(got.Stack) != 4 || len(got.Services["app"]) != 2 || len(got.Services) != 2 {
		t.Fatalf("shape = %+v", got)
	}
	app := got.Services["app"]["unhealthy"]
	if app.Effective.GraceSeconds != 10 || app.Effective.Source["graceSeconds"] != "stack" || app.Orphaned || app.Fields != (apitypes.NotificationRuleFields{}) {
		t.Fatalf("app unhealthy = %+v", app)
	}
	if c := got.Services["app"]["restart_loop"]; c.Effective.RestartThreshold != 9 || *c.Fields.RestartThreshold != 9 {
		t.Fatalf("app restart_loop = %+v", c)
	}
	if !got.Services["old"]["unhealthy"].Orphaned {
		t.Fatal("a rule of a removed service must be orphaned")
	}
	env.call(t, "DELETE", base+"/services/old/notifications/unhealthy", "", 204)
	env.call(t, "DELETE", base+"/notifications/unhealthy", "", 204)
	got = read()
	if len(got.Services) != 1 || got.Stack["unhealthy"].Effective.GraceSeconds != 120 {
		t.Fatalf("after delete = %+v", got)
	}
	env.field(t, "PUT", base+"/notifications/disk_low", `{}`, "kind")
	env.field(t, "PUT", base+"/services/app/notifications/op_failed", `{}`, "kind")
	env.field(t, "DELETE", base+"/notifications/disk_low", "", "kind")
	env.call(t, "PUT", base+"/services/a%2Fb/notifications/unhealthy", `{}`, 404)
	env.stacks.err = stacks.ErrStackNotFound
	env.call(t, "GET", "/api/stacks/nope/notifications", "", 404)
	env.call(t, "PUT", "/api/stacks/nope/notifications/unhealthy", `{}`, 404)
}
