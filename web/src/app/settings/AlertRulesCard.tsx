import { useCallback, useEffect, useState } from 'react';
import { notificationsApi as api, type NotifyKind, type NotifyRuleFields, type NotifyRules, type RuleField } from '$lib/api/notifications';
import { FIELD_INFO, formatValue, KINDS, parseValue, setFields, valueFields, type ValueField } from '$lib/notifications/rules';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import styles from './AlertRulesCard.module.css';
import { messageOf } from './notificationsShared';
import { SettingsCard } from './SettingsCard';

const COLUMNS: { label: string; fields: ValueField[] }[] = [
  { label: 'Grace', fields: ['graceSeconds'] },
  { label: 'Recovery', fields: ['recoveryHoldSeconds'] },
  { label: 'Flapping', fields: ['flapCount', 'flapWindowSeconds'] },
  { label: 'Threshold', fields: ['restartThreshold', 'diskFreePercent', 'diskFreeBytes'] },
];

/** Saves on Enter or when focus leaves; an unreadable value is marked and not sent. */
function ValueInput({ label, field, value, onCommit }: { label: string; field: ValueField; value: number; onCommit(value: number): void }) {
  const { type } = FIELD_INFO[field];
  const shown = formatValue(type, value);
  const [draft, setDraft] = useState<string>();
  const [invalid, setInvalid] = useState(false);

  function commit() {
    if (draft === undefined) return;
    const parsed = parseValue(type, draft);
    setInvalid(parsed === undefined);
    if (parsed === undefined) return;
    setDraft(undefined);
    if (draft.trim() !== shown) onCommit(parsed);
  }

  return (
    <input
      className={styles.input}
      aria-label={label}
      aria-invalid={invalid ? 'true' : undefined}
      value={draft ?? shown}
      onChange={(e) => {
        setDraft(e.target.value);
        setInvalid(false);
      }}
      onBlur={commit}
      onKeyDown={(e) => e.key === 'Enter' && commit()}
    />
  );
}

export function AlertRulesCard() {
  const [rules, setRules] = useState<NotifyRules>();
  const [loadError, setLoadError] = useState<string>();
  const [saveError, setSaveError] = useState<string>();

  const load = useCallback(
    () =>
      api.rules().then(
        (next) => {
          setRules(next);
          setLoadError(undefined);
        },
        (e: unknown) => setLoadError(messageOf(e)),
      ),
    [],
  );
  useEffect(() => void load(), [load]);

  async function save(kind: NotifyKind, fields: NotifyRuleFields) {
    setSaveError(undefined);
    // Shown at once, so a second edit of the same row builds on this one.
    setRules((prev) => prev && { ...prev, global: { ...prev.global, [kind]: fields } });
    try {
      await api.saveGlobalRule(kind, fields);
    } catch (e) {
      setSaveError(messageOf(e));
    }
    await load();
  }

  return (
    <SettingsCard id="alert-rules-h" title="Alert rules" className={styles.card} footer="Defaults for every stack. A stack's Notifications tab can override them. Durations are written like 90s, 2m or 1h.">
      {loadError && (
        <Banner kind="danger" title="Could not load the alert rules">
          {loadError}
        </Banner>
      )}
      {saveError && (
        <Banner kind="danger" title="Could not save the rule">
          {saveError}
        </Banner>
      )}
      {rules && (
        <div className={styles.scroll}>
          <table className={styles.table}>
            <thead>
              <tr>
                <th scope="col">Alert</th>
                <th scope="col">Enabled</th>
                {COLUMNS.map((c) => (
                  <th key={c.label} scope="col">
                    {c.label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {KINDS.map(({ id, optIn }) => {
                const base = rules.defaults[id];
                if (!base) return null;
                const own = setFields(rules.global[id]);
                const supported = valueFields(id);
                const reset = (field: RuleField) => {
                  const { [field]: _dropped, ...rest } = own;
                  void save(id, rest);
                };
                const resetButton = (field: RuleField, label: string) =>
                  own[field] !== undefined && (
                    <Button variant="ghost" size="xs" aria-label={`Reset ${id} ${label}`} onClick={() => reset(field)}>
                      Reset
                    </Button>
                  );
                return (
                  <tr key={id}>
                    <th scope="row">
                      <span className={styles.kind}>{id}</span>
                      {optIn && <span className={styles.note}>off by default</span>}
                    </th>
                    <td data-label="Enabled">
                      <div className={styles.value}>
                        <label className={styles.check}>
                          <input type="checkbox" aria-label={`${id} enabled`} checked={own.enabled ?? base.enabled} onChange={(e) => void save(id, { ...own, enabled: e.target.checked })} />
                        </label>
                        {resetButton('enabled', 'enabled')}
                      </div>
                    </td>
                    {COLUMNS.map((column) => {
                      const fields = column.fields.filter((f) => supported.includes(f));
                      return (
                        <td key={column.label} data-label={column.label} data-empty={fields.length === 0}>
                          {fields.length === 0 && <span className={styles.note}>—</span>}
                          <div className={styles.values} data-inline={column.label === 'Flapping'}>
                          {fields.map((field) => {
                            const label = FIELD_INFO[field].label.toLowerCase().replace('gib', 'GiB');
                            return (
                              <span key={field} className={styles.value}>
                                <ValueInput label={`${id} ${label}`} field={field} value={own[field] ?? base[field]} onCommit={(v) => void save(id, { ...own, [field]: v })} />
                                {field === 'diskFreePercent' && '%'}
                                {field === 'diskFreeBytes' && 'GiB'}
                                {field === 'flapCount' && 'in'}
                                {resetButton(field, label)}
                              </span>
                            );
                          })}
                          </div>
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </SettingsCard>
  );
}
