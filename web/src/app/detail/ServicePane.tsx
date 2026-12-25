import { useState, type ReactNode } from 'react';
import type { ServiceDetail } from '$lib/api/types';
import { hasBuild as serviceHasBuild, type ServiceTab } from '$lib/stacks/detailLocation';
import { serviceState } from '$lib/stacks/summary';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { Led } from '../components/Led';
import { Tabs } from '../components/Tabs';
import { FEATURE_MANAGED_DOCKERFILE, useServerFeature } from '../servers/ServerContext';
import styles from './ServicePane.module.css';
import { serviceCause } from './serviceCause';
import { ServiceOverview } from './ServiceOverview';
import { TerminalPanel } from './TerminalPanel';

/** The service tabs, plus Logs on phones, where the console lives in a tab instead of a dock. */
export type PaneTab = ServiceTab | 'logs';

export interface ServicePaneProps {
  service: ServiceDetail;
  tab: PaneTab;
  onTab: (tab: PaneTab) => void;
  /** The log console for the Logs tab; given on phones only, where it adds the tab. */
  logs?: ReactNode;
  onLogs: () => void;
  latestCpu: number | undefined;
  cpuHour: (number | null)[] | undefined;
  /** Shows Edit (or Close editor while `editor` is open) when given. */
  onEdit?: () => void;
  onCloseEditor?: () => void;
  /** The service editor; while present it replaces the tabs and their panel. */
  editor?: ReactNode;
  /** Starts the stack; the Terminal tab offers it when the container is not running. */
  onStart?: () => void;
  /** Image update status and controls for the header, the overview's Updates row, and its rollback note. */
  updateActions?: ReactNode;
  updateRow?: ReactNode;
  updateNote?: ReactNode;
  /** Content for the Metrics and Config tabs (a later plan fills it). */
  children?: (tab: ServiceTab) => ReactNode;
}

const TABS: { id: ServiceTab; label: string }[] = [
  { id: 'overview', label: 'Overview' },
  { id: 'metrics', label: 'Metrics' },
  { id: 'config', label: 'Config' },
];

const TERMINAL_TAB = { id: 'terminal' as const, label: 'Terminal' };

const LOGS_TAB = { id: 'logs' as const, label: 'Logs' };

const DOCKERFILE_TAB = { id: 'dockerfile' as const, label: 'Dockerfile' };

export function ServicePane({ service, tab, onTab, logs, onLogs, latestCpu, cpuHour, onEdit, onCloseEditor, editor, onStart, updateActions, updateRow, updateNote, children }: ServicePaneProps) {
  const [terminalId, setTerminalId] = useState<string>();
  const state = serviceState(service);
  const hasBuild = serviceHasBuild(service);
  const managedDockerfile = useServerFeature(FEATURE_MANAGED_DOCKERFILE);
  const rest = hasBuild && managedDockerfile ? [...TABS, DOCKERFILE_TAB, TERMINAL_TAB] : [...TABS, TERMINAL_TAB];
  const tabs = logs ? [rest[0]!, LOGS_TAB, ...rest.slice(1)] : rest;
  const cause = editor ? null : serviceCause(service);
  return (
    <div className={styles.pane}>
      <header className={styles.header}>
        <Led tone={state.tone} pulse={state.tone === 'danger'} size={8} />
        <h2 className={styles.name}>{service.name}</h2>
        <span className={styles.state} data-tone={state.tone}>
          {state.text}
        </span>
        <span className={styles.spacer} />
        {!editor && updateActions}
        <Button variant="secondary" size="sm" aria-label={`Logs for ${service.name}`} onClick={onLogs}>
          Logs
        </Button>
        {editor ? (
          <Button variant="ghost" size="sm" onClick={onCloseEditor}>
            Close editor
          </Button>
        ) : (
          onEdit && (
            <span className={styles.edit}>
              <Button variant="secondary" size="sm" aria-label={`Edit ${service.name}`} onClick={onEdit}>
                Edit
              </Button>
            </span>
          )
        )}
      </header>
      {cause && (
        <div className={styles.cause}>
          <Banner kind="danger" title={cause.title}>
            {cause.detail}
            {cause.raiseLimit && onEdit && (
              <p className={styles.causeAction}>
                <Button variant="primary" size="sm" onClick={onEdit}>
                  Raise limit
                </Button>
              </p>
            )}
          </Banner>
        </div>
      )}
      {updateNote && <div className={styles.cause}>{updateNote}</div>}
      {editor ? (
        editor
      ) : (
        <div className={styles.tabs}>
          <Tabs tabs={tabs} selected={tab} onSelect={(id) => onTab(id as PaneTab)} ariaLabel="Service sections" activation="manual">
            {(selected) =>
              selected === 'overview' ? (
                <ServiceOverview
                  service={service}
                  latestCpu={latestCpu}
                  cpuHour={cpuHour}
                  updateRow={updateRow}
                  onTerminal={(id) => {
                    setTerminalId(id);
                    onTab('terminal');
                  }}
                />
              ) : selected === 'logs' ? (
                logs
              ) : selected === 'terminal' ? (
                <TerminalPanel containers={service.containers} selectedId={terminalId} onSelect={setTerminalId} onStart={() => onStart?.()} />
              ) : (
                children?.(selected as ServiceTab)
              )
            }
          </Tabs>
        </div>
      )}
    </div>
  );
}
