import { useState } from 'react';
import { useNavigate } from 'react-router';
import type { UpdateItem } from '$lib/api/updates';
import type { Operation } from '$lib/api/types';
import { toasts } from '$lib/stores/toasts';
import { updatesStore } from '$lib/updates/store';
import { useStore } from '../hooks/useStore';
import { useServer } from '../servers/ServerContext';

export const DOCKER_DOWN = 'Docker is unreachable';

export const errorText = (e: unknown) => (e instanceof Error ? e.message : String(e));

export function useUpdates(onStarted?: (op: Operation) => void) {
  const server = useServer();
  const navigate = useNavigate();
  const store = updatesStore(server);
  const state = useStore(store);
  const live = useStore(server.live);
  const [busy, setBusy] = useState<string>();

  /** An action on one row: report a failure, then show what the server now says. */
  async function act(item: UpdateItem, run: () => Promise<unknown>) {
    setBusy(`${item.stack}/${item.service}`);
    try {
      await run();
    } catch (e) {
      toasts.push({ kind: 'danger', message: `${item.service}: ${errorText(e)}` });
    } finally {
      await store.refresh();
      setBusy(undefined);
    }
  }

  /** Follows a started update or rollback the way other stack operations are followed. */
  function started(op: Operation) {
    server.trackOperation(op);
    server.refreshRunningOps();
    onStarted?.(op);
    void navigate(server.href(`/stacks/${encodeURIComponent(op.stack)}?tab=operations&op=${encodeURIComponent(op.id)}`));
  }

  return {
    ...state,
    store,
    api: store.api,
    dockerDown: live.docker === 'unavailable' || live.events === 'disconnected',
    isBusy: (item: UpdateItem) => busy === `${item.stack}/${item.service}`,
    act,
    started,
  };
}

export type Updates = ReturnType<typeof useUpdates>;
