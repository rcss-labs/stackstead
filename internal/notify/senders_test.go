package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/rcss-labs/stackstead/internal/secret"
)

var openEvent = Event{
	Type: EventOpen, Kind: KindUnhealthy, Severity: "danger", Stack: "media", Service: "jellyfin",
	Container: "media-jellyfin-1", Message: "jellyfin is unhealthy",
	Since: time.Date(2026, 10, 18, 14, 2, 0, 0, time.UTC), At: time.Date(2026, 10, 18, 14, 4, 0, 0, time.UTC),
}

const goldenBody = `{"version":1,"type":"open","kind":"unhealthy","severity":"danger","stack":"media","service":"jellyfin","container":"media-jellyfin-1","message":"jellyfin is unhealthy","since":"2026-10-18T14:02:00Z","at":"2026-10-18T14:04:00Z","silent":false,"url":null,"channel":null}`

type captured struct {
	path, query string
	header      http.Header
	body        []byte
}

func server(t *testing.T, status int, header http.Header, reply string) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, captured{r.URL.Path, r.URL.RawQuery, r.Header.Clone(), b})
		for k, v := range header {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func testSenders(base string) senderFactory {
	return newSenderFactory(base, "1.2.3", func() time.Time { return openEvent.At })
}

func telegramTo(base string) Sender {
	return testSenders(base).sender(telegramChannel("phone"))
}

func webhookTo(u string, secrets ChannelSecrets) Sender {
	secrets.URL = secret.Secret(u)
	return testSenders("").sender(Channel{Type: TypeWebhook, Secrets: secrets})
}

func deliveryError(t *testing.T, err error) *DeliveryError {
	t.Helper()
	var de *DeliveryError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a *DeliveryError", err)
	}
	return de
}

func TestTelegramRequest(t *testing.T) {
	srv, got := server(t, 200, nil, `{"ok":true}`)
	ev := openEvent
	ev.URL, ev.Silent = "https://dash.lan/stacks/media", true
	if err := telegramTo(srv.URL).Send(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	req := (*got)[0]
	if req.path != "/bot"+fakeToken+"/sendMessage" || req.header.Get("User-Agent") != "stackstead/1.2.3" {
		t.Errorf("path %q agent %q", req.path, req.header.Get("User-Agent"))
	}
	var body struct {
		ChatID   string `json:"chat_id"`
		Text     string `json:"text"`
		Silent   bool   `json:"disable_notification"`
		Parse    string `json:"parse_mode"`
		Previews struct {
			Disabled bool `json:"is_disabled"`
		} `json:"link_preview_options"`
	}
	if err := json.Unmarshal(req.body, &body); err != nil {
		t.Fatal(err)
	}
	want := "🔴 media/jellyfin unhealthy\njellyfin is unhealthy\nsince " + ev.Since.Local().Format("15:04") + " (2m)\nhttps://dash.lan/stacks/media"
	if body.ChatID != "42" || body.Text != want || !body.Silent || body.Parse != "" || !body.Previews.Disabled {
		t.Errorf("body = %+v, want text %q", body, want)
	}
}

func TestRecoveredAndLongText(t *testing.T) {
	ev := openEvent
	ev.Type, ev.At = EventRecovered, ev.Since.Add(12*time.Minute)
	if got := renderText(ev); !strings.HasPrefix(got, "✅ media/jellyfin recovered after 12m\n") {
		t.Errorf("text = %q", got)
	}
	ev.Message = strings.Repeat("é", 5000)
	if got := []rune(renderText(ev)); len(got) > 1100 || got[len(got)-1] != '…' {
		t.Errorf("length = %d, want about 1000 ending in …", len(got))
	}
}

func TestTelegramErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		reply     string
		permanent bool
		retry     time.Duration
		msg       string
	}{
		{"flood", 429, `{"ok":false,"parameters":{"retry_after":17},"description":"Too Many Requests"}`, false, 17 * time.Second, "Too Many Requests"},
		{"bad token", 401, `{"ok":false,"description":"Unauthorized"}`, true, 0, "bot token rejected"},
		{"bad chat", 400, `{"ok":false,"description":"Bad Request: chat not found"}`, true, 0, "chat not found"},
		{"blocked", 403, `{"ok":false,"description":"Forbidden: bot was blocked by the user"}`, true, 0, "bot was blocked"},
		{"server error", 502, `oops`, false, 0, "502"},
		{"ok false", 200, `{"ok":false,"description":"nope"}`, false, 0, "nope"},
		{"echoes the token", 400, `{"ok":false,"description":"no such bot ` + fakeToken + `"}`, true, 0, "[redacted]"},
	} {
		srv, _ := server(t, tc.status, nil, tc.reply)
		de := deliveryError(t, telegramTo(srv.URL).Send(context.Background(), openEvent))
		if de.Permanent != tc.permanent || de.RetryAfter != tc.retry || !strings.Contains(de.Msg, tc.msg) {
			t.Errorf("%s: %+v", tc.name, de)
		}
		if strings.Contains(de.Error(), fakeToken) {
			t.Errorf("%s: token in error %q", tc.name, de.Error())
		}
	}
}

// *url.Error prints the whole URL, which holds the token.
func TestTelegramErrorNeverContainsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	f := testSenders(srv.URL)
	var logs bytes.Buffer
	sendErr := f.sender(telegramChannel("phone")).Send(context.Background(), openEvent)
	_, chatsErr := f.chats(context.Background(), fakeToken)
	for _, err := range []error{sendErr, chatsErr} {
		de := deliveryError(t, err)
		slog.New(slog.NewTextHandler(&logs, nil)).Error("failed", "err", err)
		if de.Permanent || strings.Contains(de.Error(), "FAKE") {
			t.Errorf("error = %+v", de)
		}
	}
	if strings.Contains(logs.String(), "FAKE") {
		t.Errorf("token logged: %s", logs.String())
	}
}

func TestWebhookSignature(t *testing.T) {
	srv, got := server(t, 204, nil, "")
	s := webhookTo(srv.URL+"/hook", ChannelSecrets{SigningSecret: "0123456789abcdef",
		Headers: map[string]secret.Secret{"Authorization": "Bearer fake"}})
	if err := s.Send(context.Background(), openEvent); err != nil {
		t.Fatal(err)
	}
	req := (*got)[0]
	if string(req.body) != goldenBody {
		t.Errorf("body = %s", req.body)
	}
	for name, want := range map[string]string{
		"Content-Type": "application/json", "User-Agent": "stackstead/1.2.3", "Authorization": "Bearer fake",
		"X-Stackstead-Timestamp": "1792332240",
		"X-Stackstead-Signature": "sha256=2b71c6387d4bcee63fb6fd680a9f9c2cdaffb7a8c6a0d6bc500b69e61edd8126",
	} {
		if got := req.header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if err := webhookTo(srv.URL, ChannelSecrets{}).Send(context.Background(), openEvent); err != nil {
		t.Fatal(err)
	}
	if h := (*got)[1].header; h.Get("X-Stackstead-Signature") != "" || h.Get("X-Stackstead-Timestamp") != "" {
		t.Error("unsigned channel sent signature headers")
	}
}

func TestWebhookStatuses(t *testing.T) {
	for _, tc := range []struct {
		status    int
		header    http.Header
		permanent bool
		retry     time.Duration
		msg       string
	}{
		{404, nil, true, 0, "404"},
		{408, nil, false, 0, "408"},
		{429, http.Header{"Retry-After": {"30"}}, false, 30 * time.Second, "429"},
		{503, nil, false, 0, "503"},
		{302, http.Header{"Location": {"/elsewhere"}}, true, 0, "redirect not followed"},
	} {
		srv, got := server(t, tc.status, tc.header, strings.Repeat("secret-body ", 1000))
		de := deliveryError(t, webhookTo(srv.URL, ChannelSecrets{}).Send(context.Background(), openEvent))
		if de.Permanent != tc.permanent || de.RetryAfter != tc.retry || !strings.Contains(de.Msg, tc.msg) {
			t.Errorf("%d: %+v", tc.status, de)
		}
		if len(*got) != 1 || strings.Contains(de.Msg, "secret-body") {
			t.Errorf("%d: %d requests, msg %q", tc.status, len(*got), de.Msg)
		}
	}
}

// A receiver that never stops talking must not be read to the end.
func TestWebhookResponseCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1024)
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := webhookTo(srv.URL, ChannelSecrets{}).Send(ctx, openEvent); err != nil {
		t.Fatalf("2xx with an endless body = %v", err)
	}
}

func TestWebhookErrorNeverContainsSecrets(t *testing.T) {
	hook := "http://user:hunter2pw@127.0.0.1:1/services/T0KENPATH?key=querysecret"
	err := webhookTo(hook, ChannelSecrets{}).Send(context.Background(), openEvent)
	msg := deliveryError(t, err).Error()
	for _, s := range []string{"hunter2pw", "T0KENPATH", "querysecret"} {
		if strings.Contains(msg, s) {
			t.Errorf("%q in %q", s, msg)
		}
	}
	got := Redact("x "+url.QueryEscape("a b/c-secret")+" a b/c-secret y", "a b/c-secret")
	if got != "x [redacted] [redacted] y" {
		t.Errorf("Redact = %q", got)
	}
}

func TestTelegramChats(t *testing.T) {
	srv, got := server(t, 200, nil, `{"ok":true,"result":[
		{"message":{"chat":{"id":7,"type":"private","first_name":"Ann"}}},
		{"channel_post":{"chat":{"id":-100,"type":"channel","title":"Alerts"}}},
		{"my_chat_member":{"chat":{"id":-100,"type":"channel","title":"Alerts"}}},
		{"my_chat_member":{"chat":{"id":8,"type":"private","username":"bob"}}}]}`)
	chats, err := testSenders(srv.URL).chats(context.Background(), fakeToken)
	if err != nil {
		t.Fatal(err)
	}
	want := []TelegramChat{{ID: 7, Type: "private", Title: "Ann"}, {ID: -100, Type: "channel", Title: "Alerts"}, {ID: 8, Type: "private", Title: "@bob"}}
	if len(chats) != 3 || chats[0] != want[0] || chats[1] != want[1] || chats[2] != want[2] {
		t.Errorf("chats = %+v", chats)
	}
	if q := (*got)[0].query; !strings.HasPrefix(q, "allowed_updates=") || strings.Contains(q, "offset") {
		t.Errorf("query = %q, updates must not be confirmed", q)
	}

	empty, _ := server(t, 200, nil, `{"ok":true,"result":[]}`)
	if chats, err := testSenders(empty.URL).chats(context.Background(), fakeToken); err != nil || chats == nil || len(chats) != 0 {
		t.Errorf("empty = %#v %v", chats, err)
	}
	busy, _ := server(t, 409, nil, `{"ok":false,"description":"Conflict: webhook is active"}`)
	_, err = testSenders(busy.URL).chats(context.Background(), fakeToken)
	if msg := deliveryError(t, err).Msg; msg != "this bot uses a webhook; enter the chat id by hand" {
		t.Errorf("409 = %q", msg)
	}
}

// Telegram echoes the text in its answer, escaped to ASCII. A long message must
// be accepted once, not taken for a failure and sent again.
func TestTelegramLongMessageIsDeliveredOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if len(utf16.Encode([]rune(in.Text))) > 4096 {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"ok":false,"description":"Bad Request: message is too long"}`)
			return
		}
		var escaped strings.Builder
		for _, u := range utf16.Encode([]rune(in.Text)) {
			fmt.Fprintf(&escaped, `\u%04x`, u)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"text":"`+escaped.String()+`"}}`)
	}))
	defer srv.Close()
	ev := openEvent
	ev.URL = "https://dash.lan/stacks/media"
	for _, msg := range []string{strings.Repeat("backup failed ", 400), strings.Repeat("שגיאה ", 900), strings.Repeat("🔥", 4000)} {
		ev.Message = msg
		if err := telegramTo(srv.URL).Send(context.Background(), ev); err != nil {
			t.Errorf("%.20q…: %v", msg, err)
		}
		if !strings.HasSuffix(renderText(ev), ev.URL) {
			t.Error("the link was cut off")
		}
	}
}
