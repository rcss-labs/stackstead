import { useCallback, useEffect, useId, useState, type FormEvent } from 'react';
import { Link } from 'react-router';
import {
  notificationsApi as api,
  type NotifyCell,
  type NotifyCells,
  type NotifyKind,
  type NotifyRuleFields,
  type NotifyRules,
  type StackNotifications,
} from '$lib/api/notifications';
import { FIELD_INFO, formatDuration, formatValue, isOverridden, KINDS, parseValue, setFields, valueFields, type ValueField } from '$lib/notifications/rules';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { Dialog } from '../components/Dialog';
import { Field } from '../components/Field';
import { Spinner } from '../components/Spinner';
import { messageOf } from '../settings/notificationsShared';
import styles from './NotificationsTab.module.css';

interface Editing {
  /** undefined edits the stack's own rule. */
  service: string | undefined;
  kind: NotifyKind;
  cell: NotifyCell;
  inherited: NotifyRuleFields;
}

const onOff = (enabled: boolean) => (enabled ? 'on' : 'off');

/** Where an inherited cell's values come from: the closest level that set any of them. */
function inheritedFrom(cell: NotifyCell): string {
  const sources = Object.values(cell.effective.source);
  return (['stack', 'global'] as const).find((level) => sources.includes(level)) ?? 'default';
}

function detailText(kind: NotifyKind, cell: NotifyCell): string {
  const { restartThreshold, graceSeconds } = cell.effective;
  const parts = [];
  if (kind === 'restart_loop') parts.push(`≥ ${restartThreshold}`);
  if (graceSeconds > 0 && valueFields(kind).includes('graceSeconds')) parts.push(`grace ${formatDuration(graceSeconds)}`);
  return parts.join(' · ');
}

function Editor({ stack, editing, onDone, onClose }: { stack: string; editing: Editing; onDone(): void; onClose(): void }) {
  const uid = useId();
  const { service, kind, cell, inherited } = editing;
  const own = setFields(cell.fields);
  const fields = valueFields(kind);
  const [enabled, setEnabled] = useState(own.enabled === undefined ? 'inherit' : onOff(own.enabled!));
  const [drafts, setDrafts] = useState<Partial<Record<ValueField, string>>>(() =>
    Object.fromEntries(fields.flatMap((f) => (own[f] === undefined ? [] : [[f, formatValue(FIELD_INFO[f].type, own[f]!)]]))),
  );
  const [invalid, setInvalid] = useState<ValueField[]>([]);
  const [error, setError] = useState<string>();
  const [pending, setPending] = useState(false);
  const inheritedText = (f: ValueField) => {
    const v = inherited[f];
    return v === undefined || v === null ? 'Inherit' : `Inherit (${formatValue(FIELD_INFO[f].type, v)})`;
  };

  async function run(action: () => Promise<unknown>) {
    setPending(true);
    setError(undefined);
    try {
      await action();
      onDone();
    } catch (e) {
      setError(messageOf(e));
      setPending(false);
    }
  }

  function save(event: FormEvent) {
    event.preventDefault();
    const next: NotifyRuleFields = {};
    if (enabled !== 'inherit') next.enabled = enabled === 'on';
    const bad: ValueField[] = [];
    for (const field of fields) {
      const text = drafts[field]?.trim();
      if (!text) continue;
      const value = parseValue(FIELD_INFO[field].type, text);
      if (value === undefined) bad.push(field);
      else next[field] = value;
    }
    setInvalid(bad);
    if (bad.length > 0) return;
    void run(() => (isOverridden(next) ? api.saveOverride(stack, service, kind, next) : api.clearOverride(stack, service, kind)));
  }

  return (
    <Dialog open title={`${kind} for ${service ?? 'the stack'}`} onClose={onClose}>
      <form className={styles.form} onSubmit={save}>
        <Field label="Enabled" id={`${uid}-enabled`}>
          {({ readOnly: _, ...c }) => (
            <select {...c} value={enabled} onChange={(e) => setEnabled(e.target.value)}>
              <option value="inherit">{inherited.enabled === undefined || inherited.enabled === null ? 'Inherit' : `Inherit (${onOff(inherited.enabled)})`}</option>
              <option value="on">On</option>
              <option value="off">Off</option>
            </select>
          )}
        </Field>
        {fields.map((field) => (
          <Field key={field} label={FIELD_INFO[field].label} id={`${uid}-${field}`} mono error={invalid.includes(field) ? 'Not a valid value' : undefined}>
            {(c) => <input {...c} value={drafts[field] ?? ''} placeholder={inheritedText(field)} onChange={(e) => setDrafts({ ...drafts, [field]: e.target.value })} />}
          </Field>
        ))}
        {error && (
          <Banner kind="danger" title="Could not save">
            {error}
          </Banner>
        )}
        <div className={styles.actions}>
          <Button variant="secondary" onClick={onClose}>
            Cancel
          </Button>
          {isOverridden(own) && (
            <Button variant="secondary" loading={pending} onClick={() => void run(() => api.clearOverride(stack, service, kind))}>
              Clear override
            </Button>
          )}
          <Button variant="primary" type="submit" loading={pending}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

export function NotificationsTab({ stackName, onData }: { stackName: string; onData(data: StackNotifications): void }) {
  const [data, setData] = useState<StackNotifications>();
  const [rules, setRules] = useState<NotifyRules>();
  const [off, setOff] = useState(false);
  const [error, setError] = useState<string>();
  const [editing, setEditing] = useState<Editing>();

  const load = useCallback(() => {
    api.stack(stackName).then(
      (next) => {
        setData(next);
        setError(undefined);
        onData(next);
      },
      (e: unknown) => setError(messageOf(e)),
    );
  }, [stackName, onData]);
  useEffect(load, [load]);
  useEffect(() => {
    // Both only add context, so a failure leaves the grid usable.
    api.rules().then(setRules, () => {});
    api.status().then((s) => setOff(!s.enabled), () => {});
  }, []);

  if (!data)
    return error ? (
      <Banner kind="danger" title="Could not load the notification rules">
        {error}
      </Banner>
    ) : (
      <Spinner />
    );

  const services = Object.entries(data.services)
    .map(([name, cells]) => ({ name, cells, orphaned: Object.values(cells).some((c) => c?.orphaned) }))
    .sort((a, b) => Number(a.orphaned) - Number(b.orphaned) || a.name.localeCompare(b.name));
  const kinds = KINDS.map((k) => k.id).filter((k) => data.stack[k] || services.some((s) => s.cells[k]));

  async function removeOrphan(service: string, cells: NotifyCells) {
    try {
      await Promise.all((Object.keys(cells) as NotifyKind[]).map((kind) => api.clearOverride(stackName, service, kind)));
    } catch (e) {
      setError(messageOf(e));
    }
    load();
  }

  function row(service: string | undefined, cells: NotifyCells) {
    return kinds.map((kind) => {
      const cell = cells[kind];
      if (!cell)
        return (
          <td key={kind} data-label={kind} data-empty="true">
            —
          </td>
        );
      const overridden = isOverridden(cell.fields);
      const state = onOff(cell.effective.enabled);
      const origin = overridden ? 'override' : `inherited from ${inheritedFrom(cell)}`;
      // What the cell would fall back to if this scope's override went away.
      const global = { ...rules?.defaults[kind], ...setFields(rules?.global[kind]) };
      const inherited = service === undefined ? global : (data!.stack[kind]?.effective ?? global);
      return (
        <td key={kind} data-label={kind}>
          <button
            type="button"
            className={styles.cell}
            data-override={overridden}
            aria-label={`${kind} for ${service ?? 'the stack'}: ${state}, ${origin}`}
            onClick={() => setEditing({ service, kind, cell, inherited })}
          >
            <span>
              {overridden && <span className={styles.dot} aria-hidden="true" />}
              {[state, detailText(kind, cell)].filter(Boolean).join(' · ')}
            </span>
            <span className={styles.origin}>{origin}</span>
          </button>
        </td>
      );
    });
  }

  return (
    <div className={styles.tab}>
      {off && (
        <Banner kind="info" title="Notifications are off. Add a channel in Settings.">
          <Link className={styles.link} to="/settings/notifications">Open notification settings</Link>
        </Banner>
      )}
      {error && (
        <Banner kind="danger" title="Notifications">
          {error}
        </Banner>
      )}
      <div className={styles.scroll}>
        <table className={styles.table}>
          <thead>
            <tr>
              <th scope="col">Applies to</th>
              {kinds.map((kind) => (
                <th key={kind} scope="col">
                  {kind}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            <tr>
              <th scope="row">Stack</th>
              {row(undefined, data.stack)}
            </tr>
            {services.map((service) => (
              <tr key={service.name}>
                <th scope="row">
                  <span className={styles.service}>{service.name}</span>
                  {service.orphaned && (
                    <span className={styles.orphan}>
                      orphaned
                      <Button variant="ghost" size="xs" aria-label={`Remove overrides of ${service.name}`} onClick={() => void removeOrphan(service.name, service.cells)}>
                        Remove
                      </Button>
                    </span>
                  )}
                </th>
                {row(service.name, service.cells)}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {editing && (
        <Editor
          stack={stackName}
          editing={editing}
          onClose={() => setEditing(undefined)}
          onDone={() => {
            setEditing(undefined);
            load();
          }}
        />
      )}
    </div>
  );
}
