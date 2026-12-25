package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/stackstead/internal/secret"
)

// Channel types.
const (
	TypeTelegram = "telegram"
	TypeWebhook  = "webhook"
)

const maxChannels = 20

// ErrNotFound is returned for a channel that does not exist.
var ErrNotFound = errors.New("notification channel not found")

// ChannelConfig is the non-secret part of a channel.
type ChannelConfig struct {
	ChatID  string   `json:"chatId,omitempty"`
	Headers []string `json:"headers,omitempty"` // webhook header names
}

// ChannelSecrets are write-only through the API.
type ChannelSecrets struct {
	BotToken, URL, SigningSecret secret.Secret
	Headers                      map[string]secret.Secret
}

// storedSecrets is the database form; secret.Secret refuses to marshal.
type storedSecrets struct {
	BotToken      string            `json:"botToken,omitempty"`
	URL           string            `json:"url,omitempty"`
	SigningSecret string            `json:"signingSecret,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
}

// Channel is one destination and its delivery status. Zero times mean never.
type Channel struct {
	ID          int64
	Name, Type  string
	Enabled     bool
	MinSeverity string
	Config      ChannelConfig
	Secrets     ChannelSecrets

	CreatedAt, LastOkAt, LastErrorAt, FailingSince, RelayedAt time.Time
	LastError                                                 string
}

// Store persists channels, rules, incidents and the public URL.
type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

const channelColumns = `id, name, type, enabled, min_severity, config, secrets, created_at,
	last_ok_at, last_error_at, last_error, failing_since, relayed_at`

func scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var (
		c                             Channel
		config, secrets               string
		created                       int64
		okAt, errAt, failing, relayed sql.NullInt64
		lastError                     sql.NullString
		stored                        storedSecrets
	)
	err := row.Scan(&c.ID, &c.Name, &c.Type, &c.Enabled, &c.MinSeverity, &config, &secrets, &created,
		&okAt, &errAt, &lastError, &failing, &relayed)
	if err != nil {
		return Channel{}, err
	}
	if err := json.Unmarshal([]byte(config), &c.Config); err != nil {
		return Channel{}, fmt.Errorf("channel %d config: %w", c.ID, err)
	}
	if err := json.Unmarshal([]byte(secrets), &stored); err != nil {
		return Channel{}, fmt.Errorf("channel %d secrets are unreadable", c.ID)
	}
	c.Secrets = ChannelSecrets{BotToken: secret.Secret(stored.BotToken), URL: secret.Secret(stored.URL),
		SigningSecret: secret.Secret(stored.SigningSecret)}
	for name, v := range stored.Headers {
		if c.Secrets.Headers == nil {
			c.Secrets.Headers = map[string]secret.Secret{}
		}
		c.Secrets.Headers[name] = secret.Secret(v)
	}
	c.CreatedAt = time.Unix(created, 0)
	c.LastOkAt, c.LastErrorAt = fromUnix(okAt), fromUnix(errAt)
	c.FailingSince, c.RelayedAt = fromUnix(failing), fromUnix(relayed)
	c.LastError = lastError.String
	return c, nil
}

func fromUnix(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.Unix(v.Int64, 0)
}

func toUnix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func (c Channel) encode() (config, secrets string, err error) {
	cfg, err := json.Marshal(c.Config)
	if err != nil {
		return "", "", err
	}
	stored := storedSecrets{BotToken: c.Secrets.BotToken.Reveal(), URL: c.Secrets.URL.Reveal(),
		SigningSecret: c.Secrets.SigningSecret.Reveal()}
	for name, v := range c.Secrets.Headers {
		if stored.Headers == nil {
			stored.Headers = map[string]string{}
		}
		stored.Headers[name] = v.Reveal()
	}
	sec, err := json.Marshal(stored)
	return string(cfg), string(sec), err
}

// Channels lists every channel in creation order.
func (s *Store) Channels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelColumns+` FROM notify_channels ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Channel(ctx context.Context, id int64) (Channel, error) {
	c, err := scanChannel(s.db.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM notify_channels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, ErrNotFound
	}
	return c, err
}

func nameError(err error) error {
	if strings.Contains(err.Error(), "UNIQUE constraint failed: notify_channels.name") {
		return invalid("name", "another channel already has this name")
	}
	return err
}

// CreateChannel inserts c, refusing a 21st channel.
func (s *Store) CreateChannel(ctx context.Context, c Channel) (Channel, error) {
	config, secrets, err := c.encode()
	if err != nil {
		return Channel{}, err
	}
	// The count and the insert are one statement, so two requests cannot both
	// take the last place.
	res, err := s.db.ExecContext(ctx, `INSERT INTO notify_channels
		(name, type, enabled, min_severity, config, secrets, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM notify_channels) < ?`,
		c.Name, c.Type, c.Enabled, c.MinSeverity, config, secrets, c.CreatedAt.Unix(), maxChannels)
	if err != nil {
		return Channel{}, nameError(err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return Channel{}, errors.Join(err, invalid("channels", fmt.Sprintf("at most %d channels", maxChannels)))
	}
	c.ID, err = res.LastInsertId()
	return c, err
}

// UpdateChannel replaces the settings and clears the failure state: the new
// settings have not failed yet.
func (s *Store) UpdateChannel(ctx context.Context, c Channel) error {
	config, secrets, err := c.encode()
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET name = ?, type = ?, enabled = ?,
		min_severity = ?, config = ?, secrets = ?, last_error_at = NULL, last_error = NULL,
		failing_since = NULL WHERE id = ?`, c.Name, c.Type, c.Enabled, c.MinSeverity, config, secrets, c.ID)
	if err != nil {
		return nameError(err)
	}
	return affected(res)
}

func affected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notify_channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return affected(res)
}

// RecordSuccess notes a delivery and ends a failing episode.
func (s *Store) RecordSuccess(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET last_ok_at = ?, failing_since = NULL WHERE id = ?`, at.Unix(), id)
	return err
}

// RecordFailure notes a final delivery failure; msg is already redacted.
func (s *Store) RecordFailure(ctx context.Context, id int64, at time.Time, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET last_error_at = ?, last_error = ?,
		failing_since = COALESCE(failing_since, ?) WHERE id = ?`, at.Unix(), msg, at.Unix(), id)
	return err
}

func (s *Store) RecordRelay(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET relayed_at = ? WHERE id = ?`, at.Unix(), id)
	return err
}

// RuleRow is one stored rule.
type RuleRow struct {
	Scope  Scope
	Kind   Kind
	Fields RuleFields
}

func (s *Store) Rules(ctx context.Context) ([]RuleRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT level, stack, service, kind, fields FROM notify_rules
		ORDER BY level, stack, service, kind`)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	defer rows.Close()
	var out []RuleRow
	for rows.Next() {
		var r RuleRow
		var fields string
		if err := rows.Scan(&r.Scope.Level, &r.Scope.Stack, &r.Scope.Service, &r.Kind, &fields); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(fields), &r.Fields); err != nil {
			return nil, fmt.Errorf("rule fields: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PutRule replaces the fields of one rule; with nothing set the rule is deleted.
func (s *Store) PutRule(ctx context.Context, sc Scope, kind Kind, f RuleFields) error {
	if f == (RuleFields{}) {
		return s.DeleteRule(ctx, sc, kind)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO notify_rules (level, stack, service, kind, fields) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (level, stack, service, kind) DO UPDATE SET fields = excluded.fields`,
		sc.Level, sc.Stack, sc.Service, kind, string(b))
	return err
}

func (s *Store) DeleteRule(ctx context.Context, sc Scope, kind Kind) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_rules WHERE level = ? AND stack = ? AND service = ? AND kind = ?`,
		sc.Level, sc.Stack, sc.Service, kind)
	return err
}

// DeleteStack drops the rules and incidents of a removed stack.
func (s *Store) DeleteStack(ctx context.Context, stack string) error {
	if stack == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM notify_rules WHERE stack = ?`, stack); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_incidents WHERE stack = ?`, stack)
	return err
}

const settingPublicURL = "notify.public_url"

func (s *Store) PublicURL(ctx context.Context) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, settingPublicURL).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetPublicURL(ctx context.Context, v string) error {
	if v == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, settingPublicURL)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, settingPublicURL, v)
	return err
}
