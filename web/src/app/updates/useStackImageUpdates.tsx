// The image update parts of the stack detail page: the stack bar, each service's header controls and overview row.
import { useState } from 'react';
import type { ServiceTarget, UpdateItem } from '$lib/api/updates';
import type { Operation } from '$lib/api/types';
import { shortDigest, updatableServices } from '$lib/updates/updates';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { RelativeTime } from '../components/RelativeTime';
import { RollbackDialog } from './RollbackDialog';
import { PolicySelect, SkipButton, UpdateButtons } from './RowActions';
import { StatusTags } from './StatusTags';
import { UpdateDialog } from './UpdateDialog';
import styles from './Updates.module.css';
import { DOCKER_DOWN, useUpdates } from './useUpdates';

export interface StackImageUpdatesOptions {
  /** Runs an action behind the page's unsaved-changes prompt. */
  guarded: (action: () => void) => void;
  onStarted: (op: Operation) => void;
}

export function useStackImageUpdates(stack: string, { guarded, onStarted }: StackImageUpdatesOptions) {
  const updates = useUpdates(onStarted);
  const [targets, setTargets] = useState<ServiceTarget[]>();
  const [rollback, setRollback] = useState<UpdateItem>();
  const items = updates.data?.services.filter((i) => i.stack === stack) ?? [];
  const all = updatableServices(items);
  const find = (service: string) => items.find((i) => i.service === service);

  const bar = all.length > 0 && (
    <div className={styles.bar}>
      <span>{all.length === 1 ? '1 image update available' : `${all.length} image updates available`}</span>
      <Button
        variant="secondary"
        size="sm"
        disabledReason={updates.dockerDown ? DOCKER_DOWN : undefined}
        onClick={() => guarded(() => setTargets(all.map((i) => ({ service: i.service }))))}
      >
        {`Update all (${all.length})`}
      </Button>
    </div>
  );

  function actions(service: string) {
    const item = find(service);
    if (!item) return null;
    return (
      <span className={styles.cardActions}>
        <StatusTags item={item} />
        <UpdateButtons item={item} updates={updates} onUpdate={() => guarded(() => setTargets([{ service }]))} onRollback={() => guarded(() => setRollback(item))} />
        <details className={styles.menu}>
          <summary aria-label={`Update options for ${service}`}>⋯</summary>
          <div className={styles.menuBody}>
            <PolicySelect item={item} updates={updates} />
            <SkipButton item={item} updates={updates} />
          </div>
        </details>
      </span>
    );
  }

  function row(service: string) {
    const item = find(service);
    if (!item) return null;
    return (
      <>
        <dt>Updates</dt>
        <dd>
          {item.checkedAt ? (
            <>
              checked <RelativeTime iso={item.checkedAt} />
            </>
          ) : (
            'not checked yet'
          )}
          {` · healthcheck: ${item.hasHealthcheck === null ? 'unknown' : item.hasHealthcheck ? 'yes' : 'no'}`}
        </dd>
      </>
    );
  }

  function note(service: string) {
    const item = find(service);
    if (item?.lastRun?.result === 'rollback_failed') {
      return (
        <Banner kind="danger" title="Rollback failed">
          The last image update could not be undone. Open the Operations tab for the output and the manual fix.
        </Banner>
      );
    }
    if (item?.lastRun?.result !== 'rolled_back') return null;
    return (
      <p className={styles.rolledBack}>
        Rolled back from {shortDigest(item.available?.digest) || 'the new image'} <RelativeTime iso={item.lastRun.at} />.
      </p>
    );
  }

  const dialogs = (
    <>
      {targets && <UpdateDialog stack={stack} targets={targets} items={items} updates={updates} onClose={() => setTargets(undefined)} />}
      {rollback && <RollbackDialog item={rollback} updates={updates} onClose={() => setRollback(undefined)} />}
    </>
  );

  return { bar, actions, row, note, dialogs };
}
