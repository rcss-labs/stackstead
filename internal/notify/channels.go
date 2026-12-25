package notify

import (
	"context"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/stackstead/internal/alerts"
	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/secret"
)

const (
	maxNameRunes   = 40
	maxHeaders     = 5
	maxSecretBytes = 4096
	testTimeout    = 15 * time.Second
)

var (
	chatIDPattern   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{1,64})$`)
	botTokenPattern = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,128}$`) // it becomes part of a URL path
	headerPattern   = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")
)

func reservedHeader(name string) bool {
	n := strings.ToLower(name)
	return n == "host" || n == "content-length" || n == "content-type" || n == "user-agent" ||
		strings.HasPrefix(n, "x-stackstead-")
}

// buildChannel validates req and merges it with the stored channel old, whose
// secrets are kept where req has none.
func buildChannel(old Channel, req apitypes.NotificationChannelRequest) (Channel, error) {
	c := Channel{ID: old.ID, Name: strings.TrimSpace(req.Name), Type: req.Type, Enabled: req.Enabled,
		MinSeverity: req.MinSeverity, CreatedAt: old.CreatedAt}
	switch {
	case c.Type != TypeTelegram && c.Type != TypeWebhook:
		return c, invalid("type", "must be telegram or webhook")
	case old.Type != "" && old.Type != c.Type:
		return c, invalid("type", "the type of a channel cannot change")
	case c.Name == "" || utf8.RuneCountInString(c.Name) > maxNameRunes:
		return c, invalid("name", "must have 1 to 40 characters")
	}
	switch c.MinSeverity {
	case "":
		c.MinSeverity = alerts.SeverityWarning
	case alerts.SeverityDanger, alerts.SeverityWarning, alerts.SeverityInfo:
	default:
		return c, invalid("minSeverity", "must be danger, warning or info")
	}
	// merged is the value to store: the new one, else the stored one.
	merged := func(v *string, stored secret.Secret) secret.Secret {
		if v == nil {
			return stored
		}
		return secret.Secret(*v)
	}
	if c.Type == TypeTelegram {
		c.Config.ChatID = strings.TrimSpace(req.Config.ChatID)
		if !chatIDPattern.MatchString(c.Config.ChatID) {
			return c, invalid("config.chatId", "must be a numeric chat id or @channelname")
		}
		c.Secrets.BotToken = merged(req.Secrets.BotToken, old.Secrets.BotToken)
		if !botTokenPattern.MatchString(c.Secrets.BotToken.Reveal()) {
			return c, invalid("secrets.botToken", "enter the bot token from @BotFather")
		}
		return c, nil
	}
	c.Secrets.URL = merged(req.Secrets.URL, old.Secrets.URL)
	u, err := url.Parse(c.Secrets.URL.Reveal())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(c.Secrets.URL.Reveal()) > maxSecretBytes {
		return c, invalid("secrets.url", "must be an http or https URL")
	}
	c.Secrets.SigningSecret = merged(req.Secrets.SigningSecret, old.Secrets.SigningSecret)
	if n := len(c.Secrets.SigningSecret.Reveal()); n != 0 && (n < 16 || n > 256) {
		return c, invalid("secrets.signingSecret", "must have 16 to 256 characters")
	}
	if err := keepsToServer(u, old, req); err != nil {
		return c, err
	}
	return c, mergeHeaders(&c, old, req)
}

// keepsToServer refuses to carry stored secrets over to another server: they
// can be set but not read, and a changed URL would hand them out.
func keepsToServer(u *url.URL, old Channel, req apitypes.NotificationChannelRequest) error {
	stored := old.Secrets.URL.Reveal()
	if stored == "" {
		return nil
	}
	if was, err := url.Parse(stored); err == nil && origin(was) == origin(u) {
		return nil
	}
	var v ValidationError
	refuse := func(field string) {
		v.Fields = append(v.Fields, apitypes.FieldError{Field: field,
			Message: "enter it again or remove it: the URL points to another server"})
	}
	if req.Secrets.SigningSecret == nil && old.Secrets.SigningSecret != "" {
		refuse("secrets.signingSecret")
	}
	for _, name := range req.Config.Headers {
		if headerValue(req.Secrets.Headers, name) != nil {
			continue
		}
		for stored := range old.Secrets.Headers {
			if strings.EqualFold(stored, name) {
				refuse("secrets.headers." + name)
			}
		}
	}
	if len(v.Fields) > 0 {
		return &v
	}
	return nil
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func headerValue(m map[string]*string, name string) *string {
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return nil
}

// mergeHeaders fills the webhook headers: config.headers names them, a value
// left out keeps the stored one and "" drops the header.
func mergeHeaders(c *Channel, old Channel, req apitypes.NotificationChannelRequest) error {
	if len(req.Config.Headers) > maxHeaders {
		return invalid("config.headers", "at most 5 headers")
	}
	seen := map[string]bool{}
	for _, name := range req.Config.Headers {
		lower := strings.ToLower(name)
		if !headerPattern.MatchString(name) || reservedHeader(name) || seen[lower] {
			return invalid("config.headers", "not an allowed header name: "+truncate(name, 64))
		}
		seen[lower] = true
		var value secret.Secret
		if v := headerValue(req.Secrets.Headers, name); v != nil {
			if *v == "" {
				continue
			}
			value = secret.Secret(*v)
		} else {
			for k, stored := range old.Secrets.Headers {
				if strings.EqualFold(k, name) {
					value = stored
				}
			}
		}
		if value == "" || len(value) > maxSecretBytes || strings.ContainsFunc(value.Reveal(), func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			return invalid("secrets.headers."+name, "enter a value of one line")
		}
		if c.Secrets.Headers == nil {
			c.Secrets.Headers = map[string]secret.Secret{}
		}
		c.Config.Headers = append(c.Config.Headers, name)
		c.Secrets.Headers[name] = value
	}
	for _, name := range slices.Sorted(maps.Keys(req.Secrets.Headers)) {
		if !seen[strings.ToLower(name)] {
			return invalid("secrets.headers."+name, "not listed in config.headers")
		}
	}
	return nil
}

func secretInfo(s secret.Secret) *apitypes.NotificationSecretInfo {
	v := s.Reveal()
	if v == "" {
		return &apitypes.NotificationSecretInfo{}
	}
	hint := "…"
	// Four characters of a short secret would be most of it.
	if r := []rune(v); len(r) >= 8 {
		hint += string(r[len(r)-4:])
	}
	return &apitypes.NotificationSecretInfo{Configured: true, Hint: hint}
}

func view(c Channel) apitypes.NotificationChannel {
	out := apitypes.NotificationChannel{
		ID: c.ID, Name: c.Name, Type: c.Type, Enabled: c.Enabled, MinSeverity: c.MinSeverity, Config: c.Config,
		CreatedAt: c.CreatedAt.UTC(), LastOkAt: timePtr(c.LastOkAt), LastErrorAt: timePtr(c.LastErrorAt),
		LastError: optional(c.LastError), FailingSince: timePtr(c.FailingSince),
	}
	if c.Type == TypeTelegram {
		out.Secrets.BotToken = secretInfo(c.Secrets.BotToken)
		return out
	}
	out.Secrets.URL = secretInfo(c.Secrets.URL)
	out.Secrets.SigningSecret = secretInfo(c.Secrets.SigningSecret)
	for name, v := range c.Secrets.Headers {
		if out.Secrets.Headers == nil {
			out.Secrets.Headers = map[string]apitypes.NotificationSecretInfo{}
		}
		out.Secrets.Headers[name] = *secretInfo(v)
	}
	return out
}

// ListChannels returns every channel without its secrets.
func (s *Service) ListChannels(ctx context.Context) ([]apitypes.NotificationChannel, error) {
	list, err := s.store.Channels(ctx)
	if err != nil {
		return nil, err
	}
	out := []apitypes.NotificationChannel{}
	for _, c := range list {
		out = append(out, view(c))
	}
	return out, nil
}

func (s *Service) CreateChannel(ctx context.Context, req apitypes.NotificationChannelRequest) (apitypes.NotificationChannel, error) {
	c, err := buildChannel(Channel{}, req)
	if err != nil {
		return apitypes.NotificationChannel{}, err
	}
	c.CreatedAt = s.deps.Now()
	if c, err = s.store.CreateChannel(ctx, c); err != nil {
		return apitypes.NotificationChannel{}, err
	}
	s.Reconfigure()
	return view(c), nil
}

func (s *Service) UpdateChannel(ctx context.Context, id int64, req apitypes.NotificationChannelRequest) (apitypes.NotificationChannel, error) {
	old, err := s.store.Channel(ctx, id)
	if err != nil {
		return apitypes.NotificationChannel{}, err
	}
	c, err := buildChannel(old, req)
	if err != nil {
		return apitypes.NotificationChannel{}, err
	}
	if err := s.store.UpdateChannel(ctx, c); err != nil {
		return apitypes.NotificationChannel{}, err
	}
	s.Reconfigure()
	if c, err = s.store.Channel(ctx, id); err != nil {
		return apitypes.NotificationChannel{}, err
	}
	return view(c), nil
}

func (s *Service) DeleteChannel(ctx context.Context, id int64) error {
	if err := s.store.DeleteChannel(ctx, id); err != nil {
		return err
	}
	s.Reconfigure()
	return nil
}

// TestChannel sends one test message with the given, possibly unsaved,
// settings. A delivery failure is a *DeliveryError.
func (s *Service) TestChannel(ctx context.Context, req apitypes.NotificationTestRequest) error {
	var old Channel
	if req.ChannelID != nil {
		var err error
		if old, err = s.store.Channel(ctx, *req.ChannelID); err != nil {
			return err
		}
		if old.Type != req.Type {
			old = Channel{ID: old.ID}
		}
	}
	name := req.Name
	if strings.TrimSpace(name) == "" {
		name = "test"
	}
	c, err := buildChannel(old, apitypes.NotificationChannelRequest{
		Name: name, Type: req.Type, Config: req.Config, Secrets: req.Secrets})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	ev := Event{Type: EventTest, Severity: alerts.SeverityInfo, Message: "Stackstead test notification", At: s.deps.Now()}
	err = s.newSender(c).Send(ctx, ev)
	if req.ChannelID != nil {
		s.record(*req.ChannelID, ev, ev.At, err)
		if err == nil && sameDestination(c, old) {
			s.succeeded(context.WithoutCancel(ctx), old, ev.At)
		}
	}
	return err
}

// sameDestination reports whether a test of a went where b's messages go.
func sameDestination(a, b Channel) bool {
	aConfig, aSecrets, aErr := a.encode()
	bConfig, bSecrets, bErr := b.encode()
	return aErr == nil && bErr == nil && aConfig == bConfig && aSecrets == bSecrets
}

// TelegramChats lists the chats seen by the bot whose token is given, or
// stored on the channel.
func (s *Service) TelegramChats(ctx context.Context, req apitypes.NotificationChatsRequest) ([]TelegramChat, error) {
	var token string
	if req.BotToken != nil {
		token = *req.BotToken
	}
	if token == "" && req.ChannelID != nil {
		c, err := s.store.Channel(ctx, *req.ChannelID)
		if err != nil {
			return nil, err
		}
		token = c.Secrets.BotToken.Reveal()
	}
	if !botTokenPattern.MatchString(token) {
		return nil, invalid("botToken", "enter the bot token from @BotFather")
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	return s.senders.chats(ctx, token)
}

// PublicURL is the address links in messages start with; "" means no links.
func (s *Service) PublicURL(ctx context.Context) (string, error) { return s.store.PublicURL(ctx) }

// SetPublicURL validates and stores the address, returning its stored form.
func (s *Service) SetPublicURL(ctx context.Context, v string) (string, error) {
	v = strings.TrimSpace(v)
	if v != "" {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
			strings.ContainsAny(v, "?#") {
			return "", invalid("publicUrl", "must be an http or https address without query, fragment or user")
		}
		v = strings.TrimRight(v, "/")
	}
	return v, s.store.SetPublicURL(ctx, v)
}
