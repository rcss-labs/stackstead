// Fixtures for the notification screen tests.
import type { NotifyEffective, NotifyKind, NotifyRuleFields, NotifyRules } from '$lib/api/notifications';
import { KINDS } from './rules';

export function effective(kind: NotifyKind, over: Partial<NotifyEffective> = {}): NotifyEffective {
  return {
    enabled: kind !== 'metrics_degraded' && kind !== 'parse_error',
    graceSeconds: kind === 'unhealthy' ? 120 : 0,
    recoveryHoldSeconds: 120,
    flapCount: 4,
    flapWindowSeconds: 1800,
    restartThreshold: 3,
    diskFreePercent: 10,
    diskFreeBytes: 5 * 1024 ** 3,
    source: {},
    ...over,
  };
}

export function rulesBody(global: Partial<Record<NotifyKind, NotifyRuleFields>> = {}): NotifyRules {
  return { defaults: Object.fromEntries(KINDS.map((k) => [k.id, effective(k.id)])) as NotifyRules['defaults'], global };
}
