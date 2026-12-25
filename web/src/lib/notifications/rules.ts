// Which rules exist per alert kind, and how their values are read and shown.
import type { NotifyCells, NotifyKind, NotifyRuleFields, RuleField, StackNotifications } from '$lib/api/notifications';

export interface KindInfo {
  id: NotifyKind;
  /** Off until the user switches it on. */
  optIn?: boolean;
  /** One-shot events have no grace, recovery or flapping. */
  oneShot?: boolean;
}

export const KINDS: readonly KindInfo[] = [
  { id: 'unhealthy' },
  { id: 'restart_loop' },
  { id: 'op_failed', oneShot: true },
  { id: 'disk_low' },
  { id: 'docker_disconnected' },
  { id: 'metrics_degraded', optIn: true },
  { id: 'parse_error', optIn: true },
  { id: 'backup_failed' },
  { id: 'backup_partial' },
];

export type ValueType = 'duration' | 'count' | 'percent' | 'gib';

export const FIELD_INFO: Record<Exclude<RuleField, 'enabled'>, { label: string; type: ValueType }> = {
  graceSeconds: { label: 'Grace', type: 'duration' },
  recoveryHoldSeconds: { label: 'Recovery', type: 'duration' },
  flapCount: { label: 'Flap count', type: 'count' },
  flapWindowSeconds: { label: 'Flap window', type: 'duration' },
  restartThreshold: { label: 'Restart threshold', type: 'count' },
  diskFreePercent: { label: 'Free percent', type: 'percent' },
  diskFreeBytes: { label: 'Free GiB', type: 'gib' },
};
export type ValueField = keyof typeof FIELD_INFO;

/** The fields a kind supports besides `enabled`. */
export function valueFields(kind: NotifyKind): ValueField[] {
  if (KINDS.find((k) => k.id === kind)?.oneShot) return [];
  const fields: ValueField[] = ['graceSeconds', 'recoveryHoldSeconds', 'flapCount', 'flapWindowSeconds'];
  if (kind === 'restart_loop') fields.push('restartThreshold');
  if (kind === 'disk_low') fields.push('diskFreePercent', 'diskFreeBytes');
  return fields;
}

const GIB = 1024 ** 3;
const UNITS: [string, number][] = [['h', 3600], ['m', 60], ['s', 1]];

export function formatDuration(seconds: number): string {
  let rest = seconds;
  let text = '';
  for (const [unit, size] of UNITS) {
    const n = Math.floor(rest / size);
    if (n > 0) text += `${n}${unit}`;
    rest -= n * size;
  }
  return text || '0';
}

export function formatValue(type: ValueType, value: number): string {
  if (type === 'duration') return formatDuration(value);
  if (type === 'gib') return String(Math.round((value / GIB) * 100) / 100);
  return String(value);
}

/** undefined when the text is not a value of this type. The server checks the ranges. */
export function parseValue(type: ValueType, text: string): number | undefined {
  const t = text.trim();
  if (type === 'duration') {
    if (t === '0') return 0;
    const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(t);
    if (!t || !m) return undefined;
    return Number(m[1] ?? 0) * 3600 + Number(m[2] ?? 0) * 60 + Number(m[3] ?? 0);
  }
  if (!/^\d+(\.\d+)?$/.test(t)) return undefined;
  const n = Number(t);
  if (type === 'count') return Number.isInteger(n) ? n : undefined;
  return type === 'gib' ? Math.round(n * GIB) : n;
}

/** The fields actually set; null means inherit. */
export function setFields(fields: NotifyRuleFields | undefined): NotifyRuleFields {
  return Object.fromEntries(Object.entries(fields ?? {}).filter(([, v]) => v !== null && v !== undefined));
}

export const isOverridden = (fields: NotifyRuleFields | undefined) => Object.keys(setFields(fields)).length > 0;

export function overrideCount(data: StackNotifications): number {
  const rows: NotifyCells[] = [data.stack, ...Object.values(data.services)];
  return rows.flatMap((cells) => Object.values(cells)).filter((cell) => isOverridden(cell?.fields)).length;
}
