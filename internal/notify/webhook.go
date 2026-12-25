package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type webhookSender struct {
	f senderFactory
	c Channel
}

// webhookBody is the documented payload; bump Version on incompatible changes.
type webhookBody struct {
	Version   int     `json:"version"`
	Type      string  `json:"type"`
	Kind      Kind    `json:"kind"`
	Severity  string  `json:"severity"`
	Stack     string  `json:"stack"`
	Service   string  `json:"service"`
	Container string  `json:"container"`
	Message   string  `json:"message"`
	Since     *string `json:"since"`
	At        *string `json:"at"`
	Silent    bool    `json:"silent"`
	URL       *string `json:"url"`
	Channel   *string `json:"channel"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func stamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	return optional(t.UTC().Format(time.RFC3339))
}

// signature is hex(HMAC-SHA256(secret, timestamp + "." + body)).
func signature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s webhookSender) Send(ctx context.Context, ev Event) error {
	fail := func(permanent bool, retry time.Duration, msg string) error {
		return &DeliveryError{Permanent: permanent, RetryAfter: retry, Msg: Redact(msg, secretsOf(s.c)...)}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(webhookBody{
		Version: 1, Type: ev.Type, Kind: ev.Kind, Severity: ev.Severity, Stack: ev.Stack, Service: ev.Service,
		Container: ev.Container, Message: ev.Message, Since: stamp(ev.Since), At: stamp(ev.At), Silent: ev.Silent,
		URL: optional(ev.URL), Channel: optional(ev.Channel),
	}); err != nil {
		return fail(true, 0, "could not encode the message")
	}
	body := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.c.Secrets.URL.Reveal(), bytes.NewReader(body))
	if err != nil {
		return fail(true, 0, "invalid webhook URL")
	}
	for name, v := range s.c.Secrets.Headers {
		req.Header.Set(name, v.Reveal())
	}
	req.Header.Set("Content-Type", "application/json")
	if key := s.c.Secrets.SigningSecret.Reveal(); key != "" {
		ts := strconv.FormatInt(s.f.now().Unix(), 10)
		req.Header.Set("X-Stackstead-Timestamp", ts)
		req.Header.Set("X-Stackstead-Signature", "sha256="+signature(key, ts, body))
	}
	resp, _, err := s.f.do(req, maxResponseBytes) //nolint:bodyclose // do reads and closes the body
	if err != nil {
		return fail(false, 0, "could not reach the webhook: "+err.Error())
	}
	switch code := resp.StatusCode; {
	case code/100 == 2:
		return nil
	case code/100 == 3:
		return fail(true, 0, fmt.Sprintf("webhook answered %d: redirect not followed", code))
	default:
		return fail(permanentStatus(code), retryAfter(resp.Header, s.f.now()), fmt.Sprintf("webhook answered %d", code))
	}
}
