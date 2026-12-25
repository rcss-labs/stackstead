package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Incidents loads every stored incident.
func (s *Store) Incidents(ctx context.Context) ([]Incident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, kind, severity, stack, service, container, message, state,
		active, first_seen, opened_at, changed_at, notified_at, flap_changes, muted_until,
		resumed_at, restart_base FROM notify_incidents ORDER BY first_seen, key`)
	if err != nil {
		return nil, fmt.Errorf("list incidents: %w", err)
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var i Incident
		var first, changed int64
		var opened, notified, muted, resumed sql.NullInt64
		var flaps string
		var times []int64
		if err := rows.Scan(&i.Key, &i.Kind, &i.Severity, &i.Stack, &i.Service, &i.Container, &i.Message,
			&i.State, &i.Active, &first, &opened, &changed, &notified, &flaps, &muted,
			&resumed, &i.RestartBase); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(flaps), &times); err != nil {
			return nil, fmt.Errorf("incident %s: %w", i.Key, err)
		}
		i.FirstSeen, i.ChangedAt = time.Unix(first, 0), time.Unix(changed, 0)
		i.OpenedAt, i.NotifiedAt, i.MutedUntil = fromUnix(opened), fromUnix(notified), fromUnix(muted)
		i.ResumedAt = fromUnix(resumed)
		for _, t := range times {
			i.FlapChanges = append(i.FlapChanges, time.Unix(t, 0))
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// SaveIncident writes everything but notified_at, which the delivery workers
// own.
func (s *Store) SaveIncident(ctx context.Context, i Incident) error {
	times := []int64{}
	for _, t := range i.FlapChanges {
		times = append(times, t.Unix())
	}
	flaps, err := json.Marshal(times)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO notify_incidents (key, kind, severity, stack, service, container,
		message, state, active, first_seen, opened_at, changed_at, flap_changes, muted_until,
		resumed_at, restart_base)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET severity = excluded.severity, message = excluded.message,
		state = excluded.state, active = excluded.active, first_seen = excluded.first_seen,
		opened_at = excluded.opened_at, changed_at = excluded.changed_at,
		flap_changes = excluded.flap_changes, muted_until = excluded.muted_until,
		resumed_at = excluded.resumed_at, restart_base = excluded.restart_base`,
		i.Key, i.Kind, i.Severity, i.Stack, i.Service, i.Container, i.Message, i.State, i.Active,
		i.FirstSeen.Unix(), toUnix(i.OpenedAt), i.ChangedAt.Unix(), string(flaps), toUnix(i.MutedUntil),
		toUnix(i.ResumedAt), i.RestartBase)
	return err
}

func (s *Store) DeleteIncident(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_incidents WHERE key = ?`, key)
	return err
}

// ForgetDeliveries clears who heard about the incident, for a new episode.
func (s *Store) ForgetDeliveries(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE notify_incidents SET notified_at = NULL WHERE key = ?`, key); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_incident_channels WHERE incident_key = ?`, key)
	return err
}

// RecordDelivery notes that a channel accepted the incident's message.
func (s *Store) RecordDelivery(ctx context.Context, key string, channel int64, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notify_incident_channels (incident_key, channel_id)
		VALUES (?, ?)`, key, channel); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notify_incidents SET notified_at = COALESCE(notified_at, ?) WHERE key = ?`,
		at.Unix(), key)
	return err
}

// IncidentChannels lists the channels that accepted the open message.
func (s *Store) IncidentChannels(ctx context.Context, key string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id FROM notify_incident_channels
		WHERE incident_key = ? ORDER BY channel_id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Unnotified lists the open incidents no channel has accepted yet.
func (s *Store) Unnotified(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key FROM notify_incidents WHERE state = ? AND notified_at IS NULL`, StateOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

// RecordError notes a failed relay: shown, but it does not make the channel
// failing, which would start another relay.
func (s *Store) RecordError(ctx context.Context, id int64, at time.Time, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET last_error_at = ?, last_error = ? WHERE id = ?`,
		at.Unix(), msg, id)
	return err
}
