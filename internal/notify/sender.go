package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const maxResponseBytes = 4 << 10

// Sender delivers one event. Errors are *DeliveryError.
type Sender interface {
	Send(ctx context.Context, ev Event) error
}

// DeliveryError is a failed delivery. Msg is already redacted.
type DeliveryError struct {
	Permanent  bool // retrying cannot help
	RetryAfter time.Duration
	Msg        string
}

func (e *DeliveryError) Error() string { return e.Msg }

// senderFactory builds the senders; they share one HTTP client.
type senderFactory struct {
	client       *http.Client
	telegramBase string
	userAgent    string
	now          func() time.Time
}

// defaultTelegramBase is never taken from configuration or the API: the bot
// token must only go to Telegram.
const defaultTelegramBase = "https://api.telegram.org"

func newSenderFactory(telegramBase, version string, now func() time.Time) senderFactory {
	if telegramBase == "" {
		telegramBase = defaultTelegramBase
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return senderFactory{
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		telegramBase: telegramBase,
		userAgent:    "stackstead/" + version,
		now:          now,
	}
}

func (f senderFactory) sender(c Channel) Sender {
	if c.Type == TypeTelegram {
		return telegramSender{f, c}
	}
	return webhookSender{f, c}
}

// do sends req and reads at most limit bytes of the reply. A transport error
// comes back without the URL, which may hold a credential.
func (f senderFactory) do(req *http.Request, limit int64) (*http.Response, []byte, error) {
	req.Header.Set("User-Agent", f.userAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil && resp.StatusCode/100 != 2 {
		body = nil
	}
	return resp, body, nil
}

// retryAfter reads a Retry-After header in seconds or as a date.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := h.Get("Retry-After")
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// permanentStatus reports whether a status cannot succeed on a retry.
func permanentStatus(code int) bool {
	return code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}
