import type { ReactNode } from 'react';
import type { ServiceDetail } from '$lib/api/types';
import { formatBytes, formatPercent, formatRate } from '$lib/format';
import type { SeriesPoint } from '$lib/metrics/series';
import type { DetailItem } from '$lib/stacks/detailLocation';
import { totalsNow } from '$lib/stacks/liveMetrics';
import { serviceState } from '$lib/stacks/summary';
import { Led } from '../components/Led';
import { PanelLabel } from '../components/PanelLabel';
import styles from './ServiceRail.module.css';

export interface ServiceRailProps {
  services: ServiceDetail[];
  selected: DetailItem;
  operationsCount: number;
  /** Absent on a connected server, which has no Notifications tab. `overrides` is unknown until loaded. */
  notifications?: { overrides: number | undefined };
  latest: Map<string, SeriesPoint>;
  onSelect: (item: DetailItem) => void;
  /** The add-service control: beside the Services label on the rail and as a trailing chip on narrow screens. */
  addSlot?: ReactNode;
  /** The add-service panel is open: it, not any rail item, is the current one. */
  adding?: boolean;
}

const isService = (selected: DetailItem | undefined, name: string) => selected?.kind === 'service' && selected.name === name;

function StackItemIcon({ d }: { d: string }) {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={d} />
    </svg>
  );
}

const FILE_ICON = 'M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8zM14 2v6h6';
const OPS_ICON = 'M4 6h16M4 12h16M4 18h10';
const BELL_ICON = 'M6 9a6 6 0 0 1 12 0c0 6 2 7 2 8H4c0-1 2-2 2-8zM10 20a2 2 0 0 0 4 0';

function netText(totals: ReturnType<typeof totalsNow>): string | undefined {
  if (totals.netRx === undefined && totals.netTx === undefined) return undefined;
  const part = (v: number | undefined) => (v === undefined ? '—' : formatRate(v));
  return `${part(totals.netRx)} · ${part(totals.netTx)}`;
}

export function ServiceRail({ services, selected: openItem, operationsCount, notifications, latest, onSelect, addSlot, adding }: ServiceRailProps) {
  // With the add panel open no rail item is current; the add entry carries that state.
  const selected = adding ? undefined : openItem;
  const totals = totalsNow(latest);
  const net = netText(totals);
  const total = (text: string | undefined) => (text === undefined ? <dd data-empty="true">—</dd> : <dd>{text}</dd>);
  return (
    <nav className={styles.rail} aria-label="Services">
      <div className={styles.group}>
        <div className={styles.labelRow}>
          <PanelLabel>Services</PanelLabel>
          {addSlot}
        </div>
        {services.map((service) => {
          const state = serviceState(service);
          const cpu = latest.get(service.name)?.cpu;
          const current = isService(selected, service.name);
          return (
            <button
              key={service.name}
              type="button"
              className={styles.service}
              data-selected={current}
              data-item={service.name}
              aria-current={current ? 'true' : undefined}
              onClick={() => onSelect({ kind: 'service', name: service.name })}
            >
              <Led tone={state.tone} pulse={state.tone === 'danger'} />
              <span className={styles.nameBlock}>
                <span className={styles.name}>{service.name}</span>{' '}
                <span className={styles.state} data-tone={state.tone}>
                  {/* The design shows the container status alone; health already shows in the LED. */}
                  {service.containers[0]?.status ?? state.text}
                </span>
              </span>{' '}
              <span className={styles.cpu}>
                <span className={styles.cpuValue} data-empty={cpu === undefined}>
                  {cpu === undefined ? '—' : formatPercent(cpu)}
                </span>
                <span className={styles.bar} aria-hidden="true">
                  <span className={styles.fill} data-cpu-fill style={{ width: `${Math.min(100, cpu ?? 0)}%` }} />
                </span>
              </span>
            </button>
          );
        })}
      </div>
      <div className={styles.group}>
        <div className={styles.labelRow}>
          <PanelLabel>Stack</PanelLabel>
        </div>
        <button
          type="button"
          className={styles.item}
          data-selected={selected?.kind === 'compose'}
          data-item="compose"
          aria-current={selected?.kind === 'compose' ? 'true' : undefined}
          onClick={() => onSelect({ kind: 'compose' })}
        >
          <StackItemIcon d={FILE_ICON} />
          <span className={styles.itemLabel}>Compose file</span>{' '}
          <span className={styles.aux}>yaml</span>
        </button>
        <button
          type="button"
          className={styles.item}
          data-selected={selected?.kind === 'operations'}
          data-item="operations"
          aria-current={selected?.kind === 'operations' ? 'true' : undefined}
          onClick={() => onSelect({ kind: 'operations' })}
        >
          <StackItemIcon d={OPS_ICON} />
          <span className={styles.itemLabel}>Operations</span>{' '}
          <span className={styles.aux}>{operationsCount}</span>
        </button>
        {notifications && (
          <button
            type="button"
            className={styles.item}
            data-selected={selected?.kind === 'notifications'}
            data-item="notifications"
            aria-current={selected?.kind === 'notifications' ? 'true' : undefined}
            onClick={() => onSelect({ kind: 'notifications' })}
          >
            <StackItemIcon d={BELL_ICON} />
            <span className={styles.itemLabel}>Notifications</span>{' '}
            <span className={styles.aux}>{notifications.overrides}</span>
          </button>
        )}
      </div>
      <dl className={styles.totals}>
        <dt>CPU</dt>
        {total(totals.cpu === undefined ? undefined : formatPercent(totals.cpu))}
        <dt>Memory</dt>
        {total(totals.mem === undefined ? undefined : formatBytes(totals.mem))}
        <dt>Net</dt>
        {total(net)}
      </dl>
    </nav>
  );
}

/** The rail as a horizontal chip scroller for narrow screens; the same selection, shown under 760px only. */
export function ServiceChips({ services, selected: openItem, notifications, onSelect, addSlot, adding }: ServiceRailProps) {
  // With the add panel open no rail item is current; the add entry carries that state.
  const selected = adding ? undefined : openItem;
  return (
    <nav className={styles.chips} aria-label="Service chips">
      {services.map((service) => {
        const state = serviceState(service);
        const current = isService(selected, service.name);
        return (
          <button
            key={service.name}
            type="button"
            className={styles.chip}
            data-selected={current}
            aria-pressed={current}
            onClick={() => onSelect({ kind: 'service', name: service.name })}
          >
            <span className={styles.square} data-tone={state.tone} data-pulse={state.tone === 'danger' ? 'true' : undefined} aria-hidden="true" />
            {service.name}
          </button>
        );
      })}
      <button type="button" className={styles.chip} data-plain data-selected={selected?.kind === 'compose'} aria-pressed={selected?.kind === 'compose'} onClick={() => onSelect({ kind: 'compose' })}>
        Compose
      </button>
      <button type="button" className={styles.chip} data-plain data-selected={selected?.kind === 'operations'} aria-pressed={selected?.kind === 'operations'} onClick={() => onSelect({ kind: 'operations' })}>
        Operations
      </button>
      {notifications && (
        <button type="button" className={styles.chip} data-plain data-selected={selected?.kind === 'notifications'} aria-pressed={selected?.kind === 'notifications'} onClick={() => onSelect({ kind: 'notifications' })}>
          Notifications
        </button>
      )}
      {addSlot && <span className={styles.addChip}>{addSlot}</span>}
    </nav>
  );
}
