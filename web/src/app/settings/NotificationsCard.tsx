import { useCallback, useEffect, useId, useState, type FormEvent } from 'react';
import { ApiError } from '$lib/api/client';
import { notificationsApi as api, type NotifyChannel, type NotifyDelivery, type NotifyStatus } from '$lib/api/notifications';
import { relativeTime } from '$lib/format';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { Field } from '../components/Field';
import { Tag } from '../components/Tag';
import { ChannelDialog } from './ChannelDialog';
import styles from './NotificationsCard.module.css';
import { messageOf, testBodyOf, requestOf } from './notificationsShared';
import { Pill, SettingsCard } from './SettingsCard';

const SEVERITY_CHIP = { danger: 'danger+', warning: 'warning+', info: 'all' } as const;

const TYPE_ICON = {
  telegram: 'M21 4 3 11l6 2 2 6 3-4 5 4z',
  webhook: 'M10 13a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-1 1M14 11a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l1-1',
} as const;

function PublicUrl() {
  const uid = useId();
  const [value, setValue] = useState('');
  const [loaded, setLoaded] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string>();
  const [saved, setSaved] = useState(false);

  useEffect(() => {
    api.settings().then(
      (s) => {
        setValue(s.publicUrl);
        setLoaded(true);
      },
      (e: unknown) => setError(messageOf(e)),
    );
  }, []);

  async function save(event: FormEvent) {
    event.preventDefault();
    if (saving || !loaded) return;
    setSaving(true);
    setError(undefined);
    setSaved(false);
    try {
      setValue((await api.saveSettings({ publicUrl: value.trim() })).publicUrl);
      setSaved(true);
    } catch (e) {
      const field = e instanceof ApiError ? e.fields.find((f) => f.field === 'publicUrl') : undefined;
      setError(field?.message ?? messageOf(e));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className={styles.publicUrl} onSubmit={(e) => void save(e)}>
      <Field label="Public URL" id={`${uid}-url`} mono error={error} hint="Used for links in messages, e.g. https://stackstead.lan. Leave empty for no links.">
        {(c) => <input {...c} value={value} disabled={!loaded} onChange={(e) => setValue(e.target.value)} />}
      </Field>
      <div className={styles.cluster}>
        <Button variant="secondary" type="submit" size="sm" loading={saving}>
          Save
        </Button>
        {saved && <span role="status">Saved</span>}
      </div>
    </form>
  );
}

function LastResult({ channel }: { channel: NotifyChannel }) {
  const { lastOkAt, lastErrorAt, lastError, failingSince } = channel;
  const failed = lastError !== null && lastError !== '' && (!!failingSince || !lastOkAt || (lastErrorAt ?? '') > lastOkAt);
  if (failed)
    return (
      <details className={styles.failed} title={lastError}>
        <summary>failed{lastErrorAt ? ` · ${relativeTime(lastErrorAt, new Date())}` : ''}</summary>
        <span>{lastError}</span>
      </details>
    );
  if (!lastOkAt) return <span className={styles.meta}>nothing sent yet</span>;
  return <span className={styles.ok}>ok · {relativeTime(lastOkAt, new Date())}</span>;
}

function Deliveries({ recent, channels, onOpen }: { recent: NotifyDelivery[]; channels: NotifyChannel[]; onOpen(): void }) {
  return (
    <details className={styles.deliveriesBox} onToggle={(e) => e.currentTarget.open && onOpen()}>
      <summary>Recent deliveries</summary>
      {recent.length === 0 ? (
        <p className={styles.meta}>Nothing sent since the server started.</p>
      ) : (
        <ul className={styles.deliveries}>
          {recent.map((d, i) => (
            <li key={i} data-ok={d.ok}>
              <span>{relativeTime(d.at, new Date())}</span>
              <span>{channels.find((c) => c.id === d.channelId)?.name ?? `channel ${d.channelId}`}</span>
              <span>{[d.type, d.kind, d.stack].filter(Boolean).join(' ')}</span>
              <span>{d.ok ? 'ok' : d.error || 'failed'}</span>
            </li>
          ))}
        </ul>
      )}
    </details>
  );
}

export function NotificationsCard() {
  const [channels, setChannels] = useState<NotifyChannel[]>();
  const [status, setStatus] = useState<NotifyStatus>();
  const [error, setError] = useState<string>();
  const [dialog, setDialog] = useState<{ channel?: NotifyChannel }>();
  const [deleting, setDeleting] = useState<NotifyChannel>();
  const [pending, setPending] = useState(false);
  const [busy, setBusy] = useState<string>();
  const [results, setResults] = useState<Record<number, { ok: boolean; text: string }>>({});

  const loadStatus = useCallback(() => {
    // Only the delivery list depends on it, so a failure leaves the channels usable.
    api.status().then(setStatus, () => {});
  }, []);
  const load = useCallback(() => {
    api.channels().then(
      (list) => {
        setChannels(list);
        setError(undefined);
      },
      (e: unknown) => setError(messageOf(e)),
    );
    loadStatus();
  }, [loadStatus]);
  useEffect(load, [load]);

  async function test(channel: NotifyChannel) {
    setBusy(`test-${channel.id}`);
    setResults(({ [channel.id]: _stale, ...rest }) => rest);
    let result = { ok: true, text: 'Test sent' };
    try {
      await api.test(testBodyOf(channel));
    } catch (e) {
      result = { ok: false, text: messageOf(e) };
    }
    setResults((prev) => ({ ...prev, [channel.id]: result }));
    setBusy(undefined);
    load();
  }

  async function toggle(channel: NotifyChannel) {
    setBusy(`toggle-${channel.id}`);
    try {
      await api.updateChannel(channel.id, { ...requestOf(channel), enabled: !channel.enabled });
      load();
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setBusy(undefined);
    }
  }

  async function remove(channel: NotifyChannel) {
    setPending(true);
    try {
      await api.deleteChannel(channel.id);
      load();
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setDeleting(undefined);
      setPending(false);
    }
  }

  const enabled = channels?.filter((c) => c.enabled).length ?? 0;

  return (
    <SettingsCard
      id="notifications-h"
      title="Notifications"
      headerEnd={
        channels && (
          <>
            {enabled > 0 ? <Pill tone="success">{`on · ${enabled} channel${enabled === 1 ? '' : 's'}`}</Pill> : <Pill tone="muted">off</Pill>}
            <Button variant="secondary" size="xs" onClick={() => setDialog({})}>
              Add channel
            </Button>
          </>
        )
      }
      footer="Alerts and failed operations are sent to these channels. Messages carry stack and service names. Tokens and URLs are stored on this server and never shown again."
    >
      {error && (
        <Banner kind="danger" title="Notifications">
          {error}
        </Banner>
      )}
      <PublicUrl />
      {channels?.length === 0 && <p>No channels yet.</p>}
      <ul className={styles.list}>
        {channels?.map((channel) => (
          <li key={channel.id} className={styles.item}>
            <div className={styles.main}>
              <span className={styles.head}>
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" role="img" aria-label={channel.type}>
                  <path d={TYPE_ICON[channel.type]} />
                </svg>
                <span className={styles.name}>{channel.name}</span>
                <Tag>{SEVERITY_CHIP[channel.minSeverity]}</Tag>
              </span>
              <LastResult channel={channel} />
            </div>
            <div className={styles.cluster}>
              <label className={styles.toggle}>
                <input type="checkbox" aria-label={`Enable ${channel.name}`} checked={channel.enabled} disabled={busy === `toggle-${channel.id}`} onChange={() => void toggle(channel)} />
                Enabled
              </label>
              <Button variant="secondary" size="xs" aria-label={`Send test to ${channel.name}`} loading={busy === `test-${channel.id}`} onClick={() => void test(channel)}>
                Send test
              </Button>
              <Button variant="secondary" size="xs" aria-label={`Edit ${channel.name}`} onClick={() => setDialog({ channel })}>
                Edit
              </Button>
              <Button variant="danger" size="xs" aria-label={`Delete ${channel.name}`} onClick={() => setDeleting(channel)}>
                Delete
              </Button>
            </div>
            {results[channel.id] && (
              <span className={styles.result} data-ok={results[channel.id].ok} role="status">
                {results[channel.id].text}
              </span>
            )}
          </li>
        ))}
      </ul>
      <Deliveries recent={status?.recent ?? []} channels={channels ?? []} onOpen={loadStatus} />
      {dialog && (
        <ChannelDialog
          channel={dialog.channel}
          onClose={() => setDialog(undefined)}
          onSaved={() => {
            setDialog(undefined);
            setResults({});
            load();
          }}
        />
      )}
      <ConfirmDialog
        open={deleting !== undefined}
        title="Delete channel"
        message={`Delete ${deleting?.name ?? ''}? No more messages are sent to it.`}
        confirmLabel="Delete channel"
        danger
        pending={pending}
        onConfirm={() => deleting && void remove(deleting)}
        onCancel={() => setDeleting(undefined)}
      />
    </SettingsCard>
  );
}
