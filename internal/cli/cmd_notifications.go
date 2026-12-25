package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/client"
)

// The server paces test messages; notifyTestWait is replaced by tests.
const notifyTestPace = 5 * time.Second

var notifyTestWait = time.After

func notificationsCommand() *Command {
	var channel int64
	return &Command{
		Name:  "notifications",
		Short: "Show and test Telegram and webhook notifications",
		Sub: []*Command{
			{
				Name: "status", Short: "Show channels and current incidents", Usage: "settings notifications status",
				Run: func(ctx context.Context, env *Env, g *globalFlags, _ []string) error {
					return withAPI(env, g, func(c *client.Client, _ string, _ Context) error {
						st, err := c.NotificationsStatus(ctx)
						if err != nil {
							return err
						}
						return printNotificationStatus(env, g, st)
					})
				},
			},
			{
				Name: "test", Short: "Send a test message", Usage: "settings notifications test [--channel ID]",
				Long:  "Without --channel every enabled channel is tested, a few seconds apart.",
				Flags: func(fs *flag.FlagSet) { fs.Int64Var(&channel, "channel", 0, "test only this channel") },
				Run: func(ctx context.Context, env *Env, g *globalFlags, _ []string) error {
					return withAPI(env, g, func(c *client.Client, _ string, _ Context) error {
						return testNotifications(ctx, env, c, channel)
					})
				},
			},
		},
	}
}

func printNotificationStatus(env *Env, g *globalFlags, st apitypes.NotificationStatus) error {
	p := newPrinter(env, g)
	if p.JSON {
		return p.JSONValue(st)
	}
	fmt.Fprintf(env.Stdout, "enabled: %t\n", st.Enabled)
	stamp := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.Local().Format("2006-01-02 15:04")
	}
	var rows [][]string
	for _, c := range st.Channels {
		lastError := "-"
		if c.LastError != nil {
			lastError = *c.LastError
		}
		rows = append(rows, []string{fmt.Sprint(c.ID), c.Name, stamp(c.LastOkAt), stamp(c.FailingSince),
			fmt.Sprint(c.Queued), lastError})
	}
	if len(rows) > 0 {
		p.Table([]string{"id", "channel", "last ok", "failing since", "queued", "last error"}, rows)
	}
	rows = nil
	for _, i := range st.Incidents {
		where := strings.Trim(i.Stack+"/"+i.Service, "/")
		rows = append(rows, []string{i.Kind, where, i.State, stamp(i.OpenedAt)})
	}
	if len(rows) > 0 {
		p.Table([]string{"incident", "stack/service", "state", "opened"}, rows)
	}
	return nil
}

func testNotifications(ctx context.Context, env *Env, c *client.Client, only int64) error {
	all, err := c.NotificationChannels(ctx)
	if err != nil {
		return err
	}
	var targets []apitypes.NotificationChannel
	for _, ch := range all {
		if ch.ID == only || (only == 0 && ch.Enabled) {
			targets = append(targets, ch)
		}
	}
	if len(targets) == 0 {
		if only != 0 {
			return exitf(ExitNotFound, "no channel with id %d", only)
		}
		return exitf(ExitNotFound, "no enabled notification channel")
	}
	failed := 0
	for _, ch := range targets {
		id := ch.ID
		// Secrets are left out: the server uses the stored ones.
		req := apitypes.NotificationTestRequest{ChannelID: &id, Name: ch.Name, Type: ch.Type, Config: ch.Config}
		err := c.NotificationsTest(ctx, req)
		var ce *client.Error
		if errors.As(err, &ce) && ce.Status == http.StatusTooManyRequests {
			select {
			case <-notifyTestWait(notifyTestPace):
			case <-ctx.Done():
				return ctx.Err()
			}
			err = c.NotificationsTest(ctx, req)
		}
		switch {
		case err == nil:
			fmt.Fprintf(env.Stdout, "%s: sent\n", ch.Name)
		case errors.As(err, &ce) && ce.Status == http.StatusBadGateway:
			failed++
			fmt.Fprintf(env.Stdout, "%s: failed: %s\n", ch.Name, ce.Message)
		default:
			return err
		}
	}
	if failed > 0 {
		return exitf(ExitGeneral, "%d of %d channels failed", failed, len(targets))
	}
	return nil
}
