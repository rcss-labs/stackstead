package notify

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/secret"
	"github.com/rcss-labs/stackstead/internal/store"
)

const fakeToken = "123456:FAKE-token-for-tests"

func openStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db)
}

func telegramChannel(name string) Channel {
	return Channel{Name: name, Type: TypeTelegram, Enabled: true, MinSeverity: "warning",
		Config: ChannelConfig{ChatID: "42"}, Secrets: ChannelSecrets{BotToken: fakeToken}}
}

func TestChannelRoundTrip(t *testing.T) {
	ctx, s := context.Background(), openStore(t)
	in := Channel{Name: "hook", Type: TypeWebhook, Enabled: true, MinSeverity: "danger",
		Config: ChannelConfig{Headers: []string{"Authorization"}},
		Secrets: ChannelSecrets{URL: "http://lan/hook", SigningSecret: "0123456789abcdef",
			Headers: map[string]secret.Secret{"Authorization": "Bearer fake"}},
		CreatedAt: time.Unix(100, 0)}
	made, err := s.CreateChannel(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Channel(ctx, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Secrets.URL.Reveal() != "http://lan/hook" || got.Secrets.Headers["Authorization"].Reveal() != "Bearer fake" ||
		got.Secrets.SigningSecret.Reveal() != "0123456789abcdef" || got.Config.Headers[0] != "Authorization" {
		t.Fatalf("round trip lost data: %+v %v", got.Config, got.Secrets.URL.Reveal())
	}
	if err := s.DeleteChannel(ctx, made.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Channel(ctx, made.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestChannelCapAndUniqueName(t *testing.T) {
	ctx, s := context.Background(), openStore(t)
	for i := range 20 {
		if _, err := s.CreateChannel(ctx, telegramChannel(fmt.Sprintf("c%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	var v *ValidationError
	if _, err := s.CreateChannel(ctx, telegramChannel("one-more")); !errors.As(err, &v) || v.Fields[0].Field != "channels" {
		t.Fatalf("21st channel: %v", err)
	}
	c, _ := s.Channel(ctx, 2)
	c.Name = "c0"
	if err := s.UpdateChannel(ctx, c); !errors.As(err, &v) || v.Fields[0].Field != "name" {
		t.Fatalf("duplicate name: %v", err)
	}
}

func TestRulesAndStackRemoval(t *testing.T) {
	ctx, s := context.Background(), openStore(t)
	put := func(level, stack, service string, f RuleFields) {
		t.Helper()
		if err := s.PutRule(ctx, Scope{level, stack, service}, KindUnhealthy, f); err != nil {
			t.Fatal(err)
		}
	}
	off := RuleFields{Enabled: ptr(false)}
	put(LevelGlobal, "", "", off)
	put(LevelStack, "media", "", off)
	put(LevelService, "media", "app", off)
	put(LevelStack, "other", "", off)
	if err := s.DeleteStack(ctx, "media"); err != nil {
		t.Fatal(err)
	}
	rules, err := s.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("rules = %+v, want only global and other", rules)
	}
	put(LevelStack, "other", "", RuleFields{}) // nothing set: the row goes
	if rules, _ = s.Rules(ctx); len(rules) != 1 {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestPublicURL(t *testing.T) {
	ctx, s := context.Background(), openStore(t)
	for _, v := range []string{"https://stackstead.lan", ""} {
		if err := s.SetPublicURL(ctx, v); err != nil {
			t.Fatal(err)
		}
		if got, err := s.PublicURL(ctx); err != nil || got != v {
			t.Fatalf("public url = %q %v, want %q", got, err, v)
		}
	}
}
