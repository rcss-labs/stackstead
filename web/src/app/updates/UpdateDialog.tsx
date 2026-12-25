import { useEffect, useState } from 'react';
import type { UpdateItem, UpdateRequest, ServiceTarget } from '$lib/api/updates';
import { executionOrder, shortDigest, timeoutText } from '$lib/updates/updates';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { Spinner } from '../components/Spinner';
import { dependsOn } from '../detail/dependsOn';
import { useServer } from '../servers/ServerContext';
import { DiffView } from '../stacks/DiffView';
import styles from './Updates.module.css';
import { errorText, type Updates } from './useUpdates';

export interface UpdateDialogProps {
  stack: string;
  targets: ServiceTarget[];
  items: UpdateItem[];
  updates: Updates;
  onClose: () => void;
}

interface Loaded {
  content?: string;
  hash?: string;
  preview?: string;
}

/** Confirms one update run. Mounted while open, so every opening reads the compose file afresh. */
export function UpdateDialog({ stack, targets, items, updates, onClose }: UpdateDialogProps) {
  const { api } = useServer();
  const [autoRollback, setAutoRollback] = useState(true);
  const [loaded, setLoaded] = useState<Loaded>();
  const [error, setError] = useState<string>();
  const [pending, setPending] = useState(false);
  const tagChange = targets.some((t) => t.tag);

  useEffect(() => {
    let current = true;
    (async () => {
      let compose: Loaded = {};
      try {
        compose = await api.compose(stack);
        if (tagChange) {
          const preview = await updates.api.preview(stack, { services: targets, autoRollback: true, hash: compose.hash });
          compose = { ...compose, preview: preview.content };
        }
      } catch (e) {
        // Without a tag change the file only decides the listed order, so the update can still be confirmed.
        if (tagChange && current) setError(errorText(e));
      }
      if (current) setLoaded(compose);
    })();
    return () => {
      current = false;
    };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const order = executionOrder(
    targets.map((t) => t.service),
    (service) => (loaded?.content === undefined ? [] : dependsOn(loaded.content, service)),
  );

  async function confirm() {
    const request: UpdateRequest = { services: order.map((s) => targets.find((t) => t.service === s)!), autoRollback };
    if (tagChange) request.hash = loaded?.hash;
    setPending(true);
    setError(undefined);
    try {
      updates.started(await updates.api.update(stack, request));
      onClose();
    } catch (e) {
      setError(errorText(e));
      setPending(false);
    }
  }

  const waiting = loaded === undefined;
  const blocked = updates.dockerDown
    ? 'Docker is unreachable'
    : waiting
      ? 'Reading the compose file'
      : tagChange && loaded.preview === undefined
        ? 'The change cannot be previewed'
        : undefined;

  return (
    <ConfirmDialog
      open
      width={tagChange ? 'lg' : 'md'}
      title={`Update ${stack}`}
      message={order.length === 1 ? 'Pulls and recreates this service.' : `Pulls and recreates ${order.length} services, one at a time in this order.`}
      confirmLabel="Update"
      confirmDisabledReason={blocked}
      pending={pending}
      onConfirm={() => void confirm()}
      onCancel={onClose}
    >
      <ol className={styles.order} aria-label="Services in update order">
        {order.map((name) => {
          const item = items.find((i) => i.stack === stack && i.service === name);
          const tag = targets.find((t) => t.service === name)?.tag;
          return (
            <li key={name}>
              <strong>{name}</strong>
              <span className={styles.mono}>
                {tag ? `${item?.image ?? ''} → ${tag}` : `${shortDigest(item?.current?.digest) || '—'} → ${shortDigest(item?.available?.digest) || '—'}`}
              </span>
              {item?.hasHealthcheck === false ? (
                <span className={styles.warning}>No healthcheck: only checks that the container keeps running for 10 seconds</span>
              ) : (
                <span className={styles.muted}>
                  {!item?.hasHealthcheck
                    ? 'Healthcheck unknown'
                    : item.healthTimeoutSeconds
                      ? `Waits for healthcheck (up to ${timeoutText(item.healthTimeoutSeconds)})`
                      : 'Waits for healthcheck'}
                </span>
              )}
            </li>
          );
        })}
      </ol>
      {tagChange && waiting && <Spinner label="Preparing the compose diff" />}
      {loaded?.preview !== undefined && <DiffView original={loaded.content ?? ''} modified={loaded.preview} ariaLabel="Changes to compose.yaml" />}
      <label className={styles.check}>
        <input type="checkbox" checked={autoRollback} aria-describedby="auto-rollback-hint" onChange={(e) => setAutoRollback(e.target.checked)} />
        Auto-rollback
      </label>
      <p id="auto-rollback-hint" className={styles.muted}>
        If a service fails its healthcheck, every service updated in this run goes back to its previous image.
      </p>
      {error && <p role="alert">{error}</p>}
    </ConfirmDialog>
  );
}
