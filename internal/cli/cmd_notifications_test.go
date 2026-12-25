package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

func TestSettingsNotificationsStatus(t *testing.T) {
	failing := "bot token rejected"
	srv := t6API(t, map[string]http.HandlerFunc{"GET /api/notifications/status": func(w http.ResponseWriter, r *http.Request) {
		t6JSON(w, 200, apitypes.NotificationStatus{Enabled: true,
			Channels:  []apitypes.NotificationChannelStatus{{ID: 1, Name: "phone", LastError: &failing}},
			Incidents: []apitypes.NotificationIncident{{Kind: "unhealthy", Stack: "media", Service: "app", State: "open"}},
		})
	}})
	te := newTestEnv(t, nil)
	t6Seed(t, te, srv.URL)
	if err := t6Run(te, "settings", "notifications", "status"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"enabled: true", "phone", "bot token rejected", "unhealthy", "media/app"} {
		if !strings.Contains(te.Out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, te.Out.String())
		}
	}
	t6NoLeak(t, te)
}

func TestSettingsNotificationsTest(t *testing.T) {
	channels := []apitypes.NotificationChannel{
		{ID: 1, Name: "phone", Type: "telegram", Enabled: true, Config: apitypes.NotificationChannelConfig{ChatID: "42"}},
		{ID: 2, Name: "off", Type: "webhook"},
		{ID: 3, Name: "hook", Type: "webhook", Enabled: true},
	}
	var sent []apitypes.NotificationTestRequest
	calls := 0
	srv := t6API(t, map[string]http.HandlerFunc{
		"GET /api/notifications/channels": func(w http.ResponseWriter, r *http.Request) { t6JSON(w, 200, channels) },
		"POST /api/notifications/test": func(w http.ResponseWriter, r *http.Request) {
			var req apitypes.NotificationTestRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			calls++
			switch {
			case calls == 2:
				t6JSON(w, 429, apitypes.ErrorBody{Error: "wait"})
			case *req.ChannelID == 3:
				t6JSON(w, 502, apitypes.ErrorBody{Error: "webhook answered 500"})
			default:
				sent = append(sent, req)
				t6JSON(w, 200, apitypes.NotificationTestResult{OK: true})
			}
		},
	})
	waits := 0
	orig := notifyTestWait
	t.Cleanup(func() { notifyTestWait = orig })
	notifyTestWait = func(time.Duration) <-chan time.Time {
		waits++
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	te := newTestEnv(t, nil)
	t6Seed(t, te, srv.URL)

	// One channel.
	if err := t6Run(te, "settings", "notifications", "test", "--channel", "1"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || *sent[0].ChannelID != 1 || sent[0].Config.ChatID != "42" || sent[0].Secrets.BotToken != nil {
		t.Fatalf("sent = %+v", sent)
	}
	// Every enabled one, waiting out the pace; a failure fails the command.
	err := t6Run(te, "settings", "notifications", "test")
	if err == nil || !strings.Contains(te.Out.String(), "hook: failed: webhook answered 500") || !strings.Contains(te.Out.String(), "phone: sent") {
		t.Fatalf("err = %v output:\n%s", err, te.Out.String())
	}
	if waits == 0 || strings.Contains(te.Out.String(), "off:") {
		t.Errorf("waits %d output:\n%s", waits, te.Out.String())
	}
	if err := t6Run(te, "settings", "notifications", "test", "--channel", "9"); t6Code(err) != ExitNotFound {
		t.Errorf("unknown channel code = %d", t6Code(err))
	}
}
