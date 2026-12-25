import { useCallback, useEffect, useState } from 'react';
import { notificationsApi, type StackNotifications } from '$lib/api/notifications';
import { overrideCount } from '$lib/notifications/rules';

/** The rail badge. `accept` takes the data the tab has just loaded; nothing is asked of a server without the tab. */
export function useOverrideCount(stack: string, available: boolean) {
  const [count, setCount] = useState<number>();
  const accept = useCallback((data: StackNotifications) => setCount(overrideCount(data)), []);
  useEffect(() => {
    // Without the badge the tab still works, so a failure shows none.
    if (available) notificationsApi.stack(stack).then(accept, () => {});
  }, [stack, available, accept]);
  return { count, accept };
}
