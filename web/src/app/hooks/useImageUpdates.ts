import { useEffect, useState } from 'react';
import type { UpdatesResponse } from '$lib/api/updates';
import { useServer } from '../servers/ServerContext';

/**
 * The image update list for the eager chrome (rail badge, stack rows). The store is imported on demand so the
 * entry chunk does not carry it; a failure just leaves the badges off.
 */
export function useImageUpdates(enabled = true): UpdatesResponse | undefined {
  const server = useServer();
  const [state, setState] = useState<{ server: unknown; data?: UpdatesResponse }>();
  useEffect(() => {
    if (!enabled) return;
    let current = true;
    let stop: (() => void) | undefined;
    import('$lib/updates/store')
      .then(({ updatesStore }) => {
        if (current) stop = updatesStore(server).subscribe((s) => setState({ server: server.live, data: s.data }));
      })
      .catch(() => {});
    return () => {
      current = false;
      stop?.();
    };
  }, [server.live, enabled]); // eslint-disable-line react-hooks/exhaustive-deps
  return enabled && state?.server === server.live ? state.data : undefined;
}
