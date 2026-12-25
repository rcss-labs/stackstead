// Package imageupdate finds newer images for the registered stacks, updates
// services on request behind a health gate and rolls them back on failure.
package imageupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Policies of a service.
const (
	PolicyOff    = "off"
	PolicyNotify = "notify"
	PolicyManual = "manual"
)

// Item results. Updating is the state of an item whose work has not finished.
const (
	ResultUpdating       = "updating"
	ResultUpdated        = "updated"
	ResultUnchanged      = "unchanged"
	ResultFailed         = "failed"
	ResultRolledBack     = "rolled_back"
	ResultRollbackFailed = "rollback_failed"
)

const (
	keptRunsPerStack = 50

	settingInterval = "updates.interval_seconds"
	settingLastRun  = "updates.last_run_at"

	interruptedMessage = "Stackstead stopped during this run; check the service and use Roll back if it is not healthy"
)

// NewerTags are the newer version tags of a check.
type NewerTags struct {
	Patch     string `json:"patch,omitempty"`
	Minor     string `json:"minor,omitempty"`
	Major     string `json:"major,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ImageDetails describes one image as its publisher labelled it.
type ImageDetails struct {
	Digest        string    `json:"digest,omitempty"` // set for newer tags only
	Created       time.Time `json:"created,omitzero"`
	Version       string    `json:"version,omitempty"`
	Revision      string    `json:"revision,omitempty"`
	Source        string    `json:"source,omitempty"`
	URL           string    `json:"url,omitempty"`
	Documentation string    `json:"documentation,omitempty"`
	Title         string    `json:"title,omitempty"`
}

// CheckDetails is what was fetched about the digest For, and about newer tags
// whose changes someone asked for.
type CheckDetails struct {
	For            string                  `json:"for,omitempty"`
	PlatformDigest string                  `json:"platformDigest,omitempty"`
	ConfigDigest   string                  `json:"configDigest,omitempty"` // the image ID in the classic image store
	Remote         ImageDetails            `json:"remote,omitzero"`
	Tags           map[string]ImageDetails `json:"tags,omitempty"`
}

// Check is the last answer of a registry about one reference and platform.
type Check struct {
	Ref, Platform    string
	CheckedAt        time.Time
	RemoteDigest     string
	Newer            NewerTags
	Details          CheckDetails
	ErrorKind, Error string
}

// Policy is a service's update policy and what it skips.
type Policy struct {
	Policy, SkipDigest, SkipTag string
}

// Rollback is the image a service can go back to. PrevImage is the previous
// `image:` text and NewImage the one the update wrote; both are empty unless
// the update changed the tag.
type Rollback struct {
	Stack, Service      string
	ImageID, RepoDigest string
	Ref, Tag            string
	RollbackRef         string
	PrevImage, NewImage string
	CreatedAt           time.Time
}

// Run is one update or rollback operation.
type Run struct {
	ID                  int64
	OpID, Stack, Action string
	StartedAt, EndedAt  time.Time
	Result              string
	AutoRollback        bool
	Items               []Item
}

// Item is one service of a run.
type Item struct {
	Row                            int64
	Service                        string
	FromRef, FromImage, FromDigest string
	ToRef, ToImage, ToDigest       string
	Result, Message                string
}

// Store persists the update centre's state.
type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func unix(t time.Time) int64 { return t.Unix() }

func fromUnix(n int64) time.Time { return time.Unix(n, 0).UTC() }

// SaveCheck replaces the stored answer for c's reference and platform.
func (s *Store) SaveCheck(ctx context.Context, c Check) error {
	newer, err := json.Marshal(c.Newer)
	if err != nil {
		return err
	}
	details, err := json.Marshal(c.Details)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO image_checks
		(ref, platform, checked_at, remote_digest, newer_tags, details, error_kind, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Ref, c.Platform, unix(c.CheckedAt), c.RemoteDigest, string(newer), string(details), c.ErrorKind, c.Error)
	if err != nil {
		return fmt.Errorf("save image check: %w", err)
	}
	return nil
}

// SaveCheckError records a failed check and keeps the earlier result.
func (s *Store) SaveCheckError(ctx context.Context, ref, platform, kind, msg string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO image_checks (ref, platform, checked_at, error_kind, error)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (ref, platform) DO UPDATE SET
		checked_at = excluded.checked_at, error_kind = excluded.error_kind, error = excluded.error`,
		ref, platform, unix(at), kind, msg)
	if err != nil {
		return fmt.Errorf("save image check error: %w", err)
	}
	return nil
}

const checkColumns = `ref, platform, checked_at, remote_digest, newer_tags, details, error_kind, error`

func scanCheck(row interface{ Scan(...any) error }) (Check, error) {
	var c Check
	var at int64
	var newer, details string
	if err := row.Scan(&c.Ref, &c.Platform, &at, &c.RemoteDigest, &newer, &details, &c.ErrorKind, &c.Error); err != nil {
		return Check{}, err
	}
	c.CheckedAt = fromUnix(at)
	// A row written by a newer or broken version reads as having no details.
	_ = json.Unmarshal([]byte(newer), &c.Newer)
	_ = json.Unmarshal([]byte(details), &c.Details)
	return c, nil
}

// Check returns the stored answer, if any.
func (s *Store) Check(ctx context.Context, ref, platform string) (Check, bool, error) {
	c, err := scanCheck(s.db.QueryRowContext(ctx, `SELECT `+checkColumns+` FROM image_checks WHERE ref = ? AND platform = ?`, ref, platform))
	if errors.Is(err, sql.ErrNoRows) {
		return Check{}, false, nil
	}
	if err != nil {
		return Check{}, false, fmt.Errorf("read image check: %w", err)
	}
	return c, true, nil
}

// PruneChecks deletes rows last checked before cutoff. Referenced images are
// checked again every run, so only unused ones get that old.
func (s *Store) PruneChecks(ctx context.Context, cutoff time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM image_checks WHERE checked_at < ?`, unix(cutoff))
	return err
}

// Policy returns the service's policy; a service without one is manual.
func (s *Store) Policy(ctx context.Context, stack, service string) (Policy, error) {
	p := Policy{Policy: PolicyManual}
	err := s.db.QueryRowContext(ctx, `SELECT policy, skip_digest, skip_tag FROM update_policies WHERE stack = ? AND service = ?`,
		stack, service).Scan(&p.Policy, &p.SkipDigest, &p.SkipTag)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Policy{}, fmt.Errorf("read update policy: %w", err)
	}
	return p, nil
}

func (s *Store) SetPolicy(ctx context.Context, stack, service, policy string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO update_policies (stack, service, policy) VALUES (?, ?, ?)
		ON CONFLICT (stack, service) DO UPDATE SET policy = excluded.policy`, stack, service, policy)
	if err != nil {
		return fmt.Errorf("save update policy: %w", err)
	}
	return nil
}

// SetSkip hides one digest and/or tag; two empty strings clear it.
func (s *Store) SetSkip(ctx context.Context, stack, service, digest, tag string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO update_policies (stack, service, policy, skip_digest, skip_tag) VALUES (?, ?, 'manual', ?, ?)
		ON CONFLICT (stack, service) DO UPDATE SET skip_digest = excluded.skip_digest, skip_tag = excluded.skip_tag`,
		stack, service, digest, tag)
	if err != nil {
		return fmt.Errorf("save skipped version: %w", err)
	}
	return nil
}

// SaveRollback replaces the service's rollback image.
func (s *Store) SaveRollback(ctx context.Context, r Rollback) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO rollback_images
		(stack, service, image_id, repo_digest, ref, tag, created_at, rollback_ref, prev_image, new_image)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Stack, r.Service, r.ImageID, r.RepoDigest, r.Ref, r.Tag, unix(r.CreatedAt), r.RollbackRef, r.PrevImage, r.NewImage)
	if err != nil {
		return fmt.Errorf("save rollback image: %w", err)
	}
	return nil
}

func (s *Store) DeleteRollback(ctx context.Context, stack, service string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM rollback_images WHERE stack = ? AND service = ?`, stack, service)
	return err
}

// Rollbacks lists every rollback image, ordered by stack and service.
func (s *Store) Rollbacks(ctx context.Context) ([]Rollback, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT stack, service, image_id, repo_digest, ref, tag, created_at, rollback_ref, prev_image, new_image
		FROM rollback_images ORDER BY stack, service`)
	if err != nil {
		return nil, fmt.Errorf("list rollback images: %w", err)
	}
	defer rows.Close()
	var out []Rollback
	for rows.Next() {
		var r Rollback
		var at int64
		if err := rows.Scan(&r.Stack, &r.Service, &r.ImageID, &r.RepoDigest, &r.Ref, &r.Tag, &at, &r.RollbackRef, &r.PrevImage, &r.NewImage); err != nil {
			return nil, fmt.Errorf("list rollback images: %w", err)
		}
		r.CreatedAt = fromUnix(at)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list rollback images: %w", err)
	}
	return out, nil
}

// Rollback returns the service's rollback image, if any.
func (s *Store) Rollback(ctx context.Context, stack, service string) (Rollback, bool, error) {
	all, err := s.Rollbacks(ctx)
	if err != nil {
		return Rollback{}, false, err
	}
	for _, r := range all {
		if r.Stack == stack && r.Service == service {
			return r, true, nil
		}
	}
	return Rollback{}, false, nil
}

// StartRun records a running operation and drops the stack's oldest runs.
func (s *Store) StartRun(ctx context.Context, opID, stack, action string, autoRollback bool, at time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO update_runs (op_id, stack, action, started_at, result, auto_rollback) VALUES (?, ?, ?, ?, 'running', ?)`,
		opID, stack, action, unix(at), autoRollback)
	if err != nil {
		return 0, fmt.Errorf("record update run: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM update_runs WHERE stack = ? AND id NOT IN
		(SELECT id FROM update_runs WHERE stack = ? ORDER BY started_at DESC, id DESC LIMIT ?)`, stack, stack, keptRunsPerStack)
	if err != nil {
		return 0, fmt.Errorf("prune update runs: %w", err)
	}
	return id, nil
}

func (s *Store) FinishRun(ctx context.Context, id int64, result string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE update_runs SET result = ?, ended_at = ? WHERE id = ?`, result, unix(at), id)
	return err
}

// SaveItem inserts it, or updates it when it was saved before.
func (s *Store) SaveItem(ctx context.Context, run int64, it *Item) error {
	if it.Row != 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE update_items SET from_ref = ?, from_image = ?, from_digest = ?, to_ref = ?, to_image = ?,
			to_digest = ?, result = ?, message = ? WHERE rowid = ?`,
			it.FromRef, it.FromImage, it.FromDigest, it.ToRef, it.ToImage, it.ToDigest, it.Result, it.Message, it.Row)
		return err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO update_items (run_id, service, from_ref, from_image, from_digest, to_ref, to_image, to_digest, result, message)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run, it.Service, it.FromRef, it.FromImage, it.FromDigest, it.ToRef, it.ToImage, it.ToDigest, it.Result, it.Message)
	if err != nil {
		return fmt.Errorf("record update item: %w", err)
	}
	it.Row, err = res.LastInsertId()
	return err
}

// History returns the stack's newest runs with their items.
func (s *Store) History(ctx context.Context, stack string, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, op_id, stack, action, started_at, ended_at, result, auto_rollback
		FROM update_runs WHERE stack = ? ORDER BY started_at DESC, id DESC LIMIT ?`, stack, limit)
	if err != nil {
		return nil, fmt.Errorf("list update runs: %w", err)
	}
	var out []Run
	for rows.Next() {
		var r Run
		var started int64
		var ended sql.NullInt64
		if err := rows.Scan(&r.ID, &r.OpID, &r.Stack, &r.Action, &started, &ended, &r.Result, &r.AutoRollback); err != nil {
			rows.Close() //nolint:sqlclosecheck // must close before the items are read, not on return
			return nil, fmt.Errorf("list update runs: %w", err)
		}
		r.StartedAt = fromUnix(started)
		if ended.Valid {
			r.EndedAt = fromUnix(ended.Int64)
		}
		out = append(out, r)
	}
	// Closed before the items are read: the database has one connection.
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list update runs: %w", err)
	}
	for i := range out {
		if out[i].Items, err = s.items(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) items(ctx context.Context, run int64) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT rowid, service, from_ref, from_image, from_digest, to_ref, to_image, to_digest, result, message
		FROM update_items WHERE run_id = ? ORDER BY rowid`, run)
	if err != nil {
		return nil, fmt.Errorf("list update items: %w", err)
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.Row, &it.Service, &it.FromRef, &it.FromImage, &it.FromDigest, &it.ToRef, &it.ToImage, &it.ToDigest, &it.Result, &it.Message); err != nil {
			return nil, fmt.Errorf("list update items: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// MarkInterrupted closes the runs a stopped server left open, so what may be
// broken stays visible.
func (s *Store) MarkInterrupted(ctx context.Context, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE update_items SET result = ?, message = ? WHERE result = ?`,
		ResultRollbackFailed, interruptedMessage, ResultUpdating); err != nil {
		return fmt.Errorf("close interrupted update items: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE update_runs SET result = 'failed', ended_at = ? WHERE result = 'running'`, unix(at)); err != nil {
		return fmt.Errorf("close interrupted update runs: %w", err)
	}
	return nil
}

// DeleteStack drops everything kept about a stack.
func (s *Store) DeleteStack(ctx context.Context, stack string) error {
	for _, table := range []string{"update_policies", "rollback_images", "update_runs"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE stack = ?`, stack); err != nil { //nolint:gosec // fixed table names
			return fmt.Errorf("forget stack %q in %s: %w", stack, table, err)
		}
	}
	return nil
}

func (s *Store) setting(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read setting %s: %w", key, err)
	}
	return v, true, nil
}

func (s *Store) setSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("save setting %s: %w", key, err)
	}
	return nil
}

// Interval is the time between scheduled checks; 0 means they are off.
func (s *Store) Interval(ctx context.Context) (time.Duration, error) {
	v, ok, err := s.setting(ctx, settingInterval)
	if err != nil || !ok {
		return DefaultInterval, err
	}
	n, err := strconv.Atoi(v)
	if err != nil || !validInterval(n) {
		return DefaultInterval, nil //nolint:nilerr // an unreadable setting means the default
	}
	return time.Duration(n) * time.Second, nil
}

func (s *Store) SetInterval(ctx context.Context, seconds int) error {
	return s.setSetting(ctx, settingInterval, strconv.Itoa(seconds))
}

// LastRun is when a scheduled or full check last finished; zero if never.
func (s *Store) LastRun(ctx context.Context) (time.Time, error) {
	v, ok, err := s.setting(ctx, settingLastRun)
	if err != nil || !ok {
		return time.Time{}, err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, nil //nolint:nilerr // an unreadable time means never
	}
	return fromUnix(n), nil
}

func (s *Store) SetLastRun(ctx context.Context, at time.Time) error {
	return s.setSetting(ctx, settingLastRun, strconv.FormatInt(unix(at), 10))
}
