// Shared fake backend for the image update tests: the real live store on a fake /api/events stream.
import { startLive, stopLive } from '$lib/stores/live';
import { toasts } from '$lib/stores/toasts';
import { updateItem, updates } from '$lib/updates/fixtures';
import type { UpdatesResponse } from '$lib/api/updates';
import { installFakeFetch, installFakeStream, type FakeFetch, type FakeStream, type Routes } from '../../vitest-setup';

export interface UpdatesHarness {
  fake: FakeFetch;
  stream: FakeStream;
  /** Mutable: what GET /api/updates answers. */
  data: UpdatesResponse;
  calls: (method: string, path: string) => FakeFetch['calls'];
  /** Sends one `updates` message on /api/events. */
  announce: () => void;
  restore: () => Promise<void>;
  /** The number of list reads once the mount and the stream's first resync have run. */
  settledReads: () => Promise<number>;
}

export const compose = 'services:\n  jellyfin:\n    image: jellyfin/jellyfin:10.9\n    depends_on: [db]\n  db:\n    image: postgres:16.1\n';

export function installUpdates(data: UpdatesResponse = updates([updateItem()]), routes: Routes = {}): UpdatesHarness {
  toasts.reset();
  const h = { data } as UpdatesHarness;
  h.fake = installFakeFetch({
    'GET /api/updates': () => ({ body: h.data }),
    'GET /api/status': { body: { docker: 'ok', compose: '2.29.0', events: 'connected', metricsDegraded: false } },
    'GET /api/stacks/media/compose': { body: { content: compose, hash: 'h1' } },
    ...routes,
  });
  h.stream = installFakeStream({ '/api/events': [] });
  startLive({ fetchStatus: () => fetch('/api/status').then((r) => r.json()) });
  let seq = 0;
  h.announce = () => h.stream.push('/api/events', `event: updates\ndata: {"checking":false,"seq":${++seq}}\n\n`);
  h.calls = (method, path) => h.fake.calls.filter((c) => c.method === method && c.path === path);
  h.settledReads = async () => {
    await new Promise((r) => setTimeout(r, 30));
    return h.calls('GET', '/api/updates').length;
  };
  h.restore = async () => {
    stopLive();
    h.stream.restore();
    h.fake.restore();
    await new Promise((r) => setTimeout(r, 5)); // useStore releases its subscriptions on the next task
  };
  return h;
}
