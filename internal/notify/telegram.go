package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

// maxUpdatesBytes is the cap for getUpdates, whose reply lists whole messages.
const maxUpdatesBytes = 1 << 20

// maxSentBytes is the cap for sendMessage, whose reply repeats the text with
// every non-ASCII character escaped. A reply cut short would look like a
// failure and the message would be sent again.
const maxSentBytes = 64 << 10

const maxDescriptionRunes = 200

type telegramSender struct {
	f senderFactory
	c Channel
}

type telegramReply struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// call makes one Bot API request. The token is part of the path, so every
// message built here goes through Redact.
func (f senderFactory) telegram(ctx context.Context, token, method, path string, body []byte, limit int64) (telegramReply, *DeliveryError) {
	fail := func(permanent bool, retry time.Duration, msg string) (telegramReply, *DeliveryError) {
		return telegramReply{}, &DeliveryError{Permanent: permanent, RetryAfter: retry, Msg: Redact(msg, token)}
	}
	req, err := http.NewRequestWithContext(ctx, method, f.telegramBase+"/bot"+token+path, bytes.NewReader(body))
	if err != nil {
		return fail(true, 0, "invalid bot token")
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, raw, err := f.do(req, limit) //nolint:bodyclose // do reads and closes the body
	if err != nil {
		return fail(false, 0, "could not reach Telegram: "+err.Error())
	}
	var reply telegramReply
	jsonErr := json.Unmarshal(raw, &reply)
	if resp.StatusCode/100 == 2 && jsonErr == nil && reply.OK {
		return reply, nil
	}
	desc := reply.Description
	if desc == "" {
		desc = fmt.Sprintf("status %d", resp.StatusCode)
	}
	// Redact before truncating, or a cut token would survive.
	desc = truncate(Redact(desc, token), maxDescriptionRunes)
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fail(true, 0, "Telegram: bot token rejected")
	case resp.StatusCode == http.StatusTooManyRequests:
		return fail(false, time.Duration(reply.Parameters.RetryAfter)*time.Second, "Telegram: "+desc)
	case resp.StatusCode/100 == 2:
		return fail(false, 0, "Telegram: "+desc)
	}
	return fail(permanentStatus(resp.StatusCode), 0, "Telegram: "+desc)
}

func (s telegramSender) Send(ctx context.Context, ev Event) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":              s.c.Config.ChatID,
		"text":                 renderText(ev),
		"disable_notification": ev.Silent,
		"link_preview_options": map[string]bool{"is_disabled": true},
	})
	if err != nil {
		return &DeliveryError{Permanent: true, Msg: "could not encode the message"}
	}
	if _, de := s.f.telegram(ctx, s.c.Secrets.BotToken.Reveal(), http.MethodPost, "/sendMessage", body, maxSentBytes); de != nil {
		return de
	}
	return nil
}

// TelegramChat is a chat the bot has seen recently.
type TelegramChat = apitypes.TelegramChat

// chats lists the distinct chats in the bot's pending updates. No offset is
// sent, so nothing is confirmed and the bot's own use is not disturbed.
func (f senderFactory) chats(ctx context.Context, token string) ([]TelegramChat, error) {
	query := "?allowed_updates=" + url.QueryEscape(`["message","channel_post","my_chat_member"]`)
	reply, de := f.telegram(ctx, token, http.MethodGet, "/getUpdates"+query, nil, maxUpdatesBytes)
	if de != nil {
		if strings.Contains(strings.ToLower(de.Msg), "webhook") {
			de.Msg = "this bot uses a webhook; enter the chat id by hand"
		}
		return nil, de
	}
	type chat struct {
		ID        int64  `json:"id"`
		Type      string `json:"type"`
		Title     string `json:"title"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
	}
	type holder struct {
		Chat *chat `json:"chat"`
	}
	var updates []struct {
		Message      holder `json:"message"`
		ChannelPost  holder `json:"channel_post"`
		MyChatMember holder `json:"my_chat_member"`
	}
	if err := json.Unmarshal(reply.Result, &updates); err != nil {
		return nil, &DeliveryError{Msg: "Telegram: unreadable list of updates"}
	}
	out := []TelegramChat{}
	seen := map[int64]bool{}
	for _, u := range updates {
		for _, h := range []holder{u.Message, u.ChannelPost, u.MyChatMember} {
			c := h.Chat
			if c == nil || seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			title := c.Title
			if title == "" && c.Username != "" {
				title = "@" + c.Username
			}
			if title == "" {
				title = c.FirstName
			}
			out = append(out, TelegramChat{ID: c.ID, Type: c.Type, Title: title})
		}
	}
	return out, nil
}
