import { describe, expect, it } from 'vitest';
import type { Alert, StorageKindTotals, StorageOverview } from '../api/types';
import { EXCLUDED_ALERT_KINDS, RECLAIMABLE_CARD_MIN, failingServices, issueCards, reclaimableTotal } from './issues';

const GIB = 1024 ** 3;

function alert(over: Partial<Alert> = {}): Alert {
  return {
    kind: 'exited',
    severity: 'danger',
    stack: 'web',
    service: 'app',
    message: 'app exited (1)',
    since: '2026-10-19T10:00:00Z',
    ...over,
  };
}

function totals(reclaimable: number | null): StorageKindTotals {
  return {
    count: 1,
    size: null,
    reclaimable,
    sizesAt: null,
    refreshing: false,
    error: '',
  };
}

function storage(images: number | null, containers: number | null, volumes: number | null, buildCache: number | null): StorageOverview {
  return {
    images: totals(images),
    containers: totals(containers),
    volumes: totals(volumes),
    buildCache: totals(buildCache),
    topContainers: [],
    declarationsUnknown: [],
  };
}

describe('issueCards', () => {
  it('is undefined until alerts are loaded, and empty with no alerts and nothing reclaimable', () => {
    expect(issueCards({ alerts: undefined, storage: storage(GIB, 0, 0, 0) })).toBeUndefined();
    expect(issueCards({ alerts: [], storage: undefined })).toEqual([]);
    expect(issueCards({ alerts: [], storage: storage(0, 0, 0, 0) })).toEqual([]);
  });

  it('every documented kind maps to its primary action and title', () => {
    const rows: [string, string, unknown][] = [
      ['exited', 'app exited', { label: 'Up stack', kind: 'act', stack: 'web', action: 'up' }],
      [
        'unhealthy',
        'app is unhealthy',
        {
          label: 'Restart stack',
          kind: 'act',
          stack: 'web',
          action: 'restart',
        },
      ],
      [
        'restart_loop',
        'app is restart looping',
        {
          label: 'Restart stack',
          kind: 'act',
          stack: 'web',
          action: 'restart',
        },
      ],
      ['port_clash', 'Port conflict', { label: 'Open stack', kind: 'navigate', href: '/stacks/web' }],
      ['override', 'Override file ignored', { label: 'Open stack', kind: 'navigate', href: '/stacks/web' }],
      [
        'parse_error',
        'Compose file cannot be parsed',
        {
          label: 'Open compose',
          kind: 'navigate',
          href: '/stacks/web?tab=compose',
        },
      ],
      ['something_new', 'something new', { label: 'Open stack', kind: 'navigate', href: '/stacks/web' }],
    ];
    for (const [kind, title, primary] of rows) {
      const [card] = issueCards({
        alerts: [alert({ kind })],
        storage: undefined,
      })!;
      expect(card.title, kind).toBe(title);
      expect(card.primary, kind).toEqual(primary);
      expect(card.kind).toBe(kind);
    }
    expect([...EXCLUDED_ALERT_KINDS].sort()).toEqual(['docker_disconnected', 'metrics_degraded']);
    const cards = issueCards({
      alerts: [alert({ kind: 'docker_disconnected' }), alert({ kind: 'metrics_degraded' }), alert({ kind: 'override' })],
      storage: undefined,
    })!;
    expect(cards.map((c) => c.kind)).toEqual(['override']);
  });

  it('carries message, since, tone and where from the alert, in server order', () => {
    const cards = issueCards({
      alerts: [alert({ severity: 'warning', message: 'first', since: 's1' }), alert({ severity: 'info', message: 'second', since: 's2' })],
      storage: undefined,
    })!;
    expect(cards.map((c) => [c.message, c.since, c.tone])).toEqual([
      ['first', 's1', 'warning'],
      ['second', 's2', 'info'],
    ]);
    expect(cards[0].where).toEqual({
      label: 'web',
      href: '/stacks/web',
      mono: true,
    });
    expect(new Set(cards.map((c) => c.id)).size).toBe(2);
  });

  it('unhealthy pulses, exited does not', () => {
    const cards = issueCards({
      alerts: [alert({ kind: 'unhealthy' }), alert({ kind: 'exited' }), alert({ kind: 'restart_loop' })],
      storage: undefined,
    })!;
    expect(cards.map((c) => c.pulse)).toEqual([true, false, false]);
  });

  it('Open logs only when stack and service are known', () => {
    const [both, noService, noStack] = issueCards({
      alerts: [alert(), alert({ service: undefined }), alert({ stack: undefined, container: 'c1' })],
      storage: undefined,
    })!;
    expect(both.secondary).toEqual({
      label: 'Open logs',
      kind: 'navigate',
      href: '/stacks/web?tab=logs&service=app',
    });
    expect(noService.secondary).toBeUndefined();
    expect(noStack.secondary).toBeUndefined();
  });

  it('a container-only alert links to the container and never acts', () => {
    for (const kind of ['exited', 'unhealthy', 'restart_loop']) {
      const [card] = issueCards({
        alerts: [
          alert({
            kind,
            stack: undefined,
            service: undefined,
            container: 'lone one',
          }),
        ],
        storage: undefined,
      })!;
      expect(card.where).toEqual({
        label: 'lone one',
        href: '/containers/lone%20one',
        mono: true,
      });
      expect(card.primary).toEqual({
        label: 'Open container',
        kind: 'navigate',
        href: '/containers/lone%20one',
      });
    }
  });

  it('names with spaces and # are encoded in hrefs', () => {
    const [card] = issueCards({
      alerts: [alert({ kind: 'port_clash', stack: 'my #stack', service: 'a b' })],
      storage: undefined,
    })!;
    expect(card.where?.href).toBe('/stacks/my%20%23stack');
    expect(card.primary).toEqual({
      label: 'Open stack',
      kind: 'navigate',
      href: '/stacks/my%20%23stack',
    });
    expect(card.secondary).toEqual({
      label: 'Open logs',
      kind: 'navigate',
      href: '/stacks/my%20%23stack?tab=logs&service=a%20b',
    });
  });

  it('the storage card sums reclaimable, lists only positive kinds, sorts last, appears at exactly 1 GiB and is absent below', () => {
    expect(RECLAIMABLE_CARD_MIN).toBe(GIB);
    const cards = issueCards({
      alerts: [alert()],
      storage: storage(GIB - 1048576, 1048576, 0, null),
    })!;
    expect(cards).toHaveLength(2);
    const card = cards[1];
    expect(card).toMatchObject({
      kind: 'reclaimable',
      tone: 'info',
      pulse: false,
      where: { label: 'storage', href: '/storage', mono: false },
      title: '1.0 GiB can be freed',
      message: '1023.0 MiB dangling images · 1.0 MiB container layers',
      primary: { label: 'Review cleanup', kind: 'navigate', href: '/storage' },
    });
    expect(card.since).toBeUndefined();
    expect(card.secondary).toBeUndefined();

    const all = issueCards({
      alerts: [],
      storage: storage(GIB, 2048, 3072, 4096),
    })![0];
    expect(all.message).toBe('1.0 GiB dangling images · 2.0 KiB container layers · 3.0 KiB unused volumes · 4.0 KiB build cache');

    expect(issueCards({ alerts: [], storage: storage(GIB - 1, 0, 0, 0) })).toEqual([]);
    expect(issueCards({ alerts: [], storage: storage(null, null, null, null) })).toEqual([]);
  });
});

describe('reclaimableTotal', () => {
  it('treats null as 0', () => {
    expect(reclaimableTotal(undefined)).toBe(0);
    expect(reclaimableTotal(storage(null, 5, null, 7))).toBe(12);
  });
});

describe('failingServices', () => {
  it('is distinct, per stack, and ignores non-container kinds', () => {
    const alerts = [
      alert({ kind: 'exited', service: 'b' }),
      alert({ kind: 'unhealthy', service: 'a' }),
      alert({ kind: 'restart_loop', service: 'b' }),
      alert({ kind: 'port_clash', service: 'z' }),
      alert({ kind: 'exited', stack: 'other', service: 'q' }),
      alert({ kind: 'exited', service: undefined }),
    ];
    expect(failingServices(alerts, 'web')).toEqual(['b', 'a']);
    expect(failingServices(undefined, 'web')).toEqual([]);
  });
});

describe('issue ranking and the memory-limit fix', () => {
  it('ranks danger before warning before info, keeping server order within a tier', () => {
    const cards = issueCards({
      alerts: [
        alert({ kind: 'port_clash', severity: 'warning', service: undefined, stack: 'a' }),
        alert({ kind: 'exited', severity: 'danger', stack: 'b' }),
        alert({ kind: 'override', severity: 'info', service: undefined, stack: 'c' }),
        alert({ kind: 'unhealthy', severity: 'danger', stack: 'd' }),
      ],
      storage: storage(2 * GIB, 0, 0, 0),
    })!;
    expect(cards.map((c) => c.tone)).toEqual(['danger', 'danger', 'warning', 'info', 'info']);
    expect(cards.map((c) => c.where?.label)).toEqual(['b', 'd', 'a', 'c', 'storage']);
  });

  it('offers Raise memory limit only for exit 137 with a limit, linking to the service editor', () => {
    const oom = alert({ kind: 'restart_loop', exitCode: 137, memLimit: 512 * 1024 ** 2, stack: 'paperless', service: 'tika' });
    const [card] = issueCards({ alerts: [oom], storage: undefined })!;
    expect(card.primary).toEqual({ label: 'Raise memory limit', kind: 'navigate', href: '/stacks/paperless?service=tika&edit=1' });
    expect(card.secondary?.label).toBe('Open logs');
    expect(card.message).toMatch(/exit 137/i);
    expect(card.message).toMatch(/512\.0 MiB/);

    for (const over of [{ exitCode: 1 }, { exitCode: 0 }, { exitCode: undefined }, { memLimit: undefined }, { memLimit: 0 }, { service: undefined }, { kind: 'unhealthy' }]) {
      const [other] = issueCards({ alerts: [{ ...oom, ...over }], storage: undefined })!;
      expect(other.primary?.label, JSON.stringify(over)).not.toBe('Raise memory limit');
    }
    const [exited] = issueCards({ alerts: [{ ...oom, kind: 'exited' }], storage: undefined })!;
    expect(exited.primary?.label).toBe('Raise memory limit');
  });
});

describe('notification alert kinds', () => {
  const hostAlert = (kind: string) => alert({ kind, stack: undefined, service: undefined, severity: 'warning' });

  it('names low disk and a failing channel and links to where each is fixed', () => {
    const [disk, notify] = issueCards({ alerts: [hostAlert('disk_low'), hostAlert('notify_failing')], storage: undefined })!;
    expect(disk.title).toBe('Low disk space');
    expect(disk.primary).toEqual({ label: 'Review storage', kind: 'navigate', href: '/storage' });
    expect(notify.title).toBe('Notifications are failing');
    expect(notify.primary).toEqual({ label: 'Open settings', kind: 'navigate', href: '/settings/notifications' });
  });
});
