// One image update list per server, shared by the screen, the service cards and the badges. It loads while
// somebody is watching and refetches on every `updates` message and after a reconnect. No timers.
import { createUpdatesApi, type UpdatesApi, type UpdatesResponse } from '$lib/api/updates';
import { writable, type Readable } from '$lib/store';
import type { LiveChange, LiveState } from '$lib/stores/live';

export interface UpdatesState {
  data?: UpdatesResponse;
  error?: string;
}

export interface UpdatesSource {
  /** '' is this server. */
  slug: string;
  id: string;
  local: boolean;
  live: Readable<LiveState>;
  changes: Readable<LiveChange | null>;
}

export interface UpdatesStore extends Readable<UpdatesState> {
  api: UpdatesApi;
  refresh: () => Promise<void>;
}

// Keyed by the live store: a server scope is rebuilt (and must start afresh) when its server is reconnected.
const stores = new WeakMap<Readable<LiveState>, UpdatesStore>();

export function updatesStore(server: UpdatesSource): UpdatesStore {
  const existing = stores.get(server.live);
  if (existing) return existing;
  const api = createUpdatesApi(server.local ? '' : `/api/servers/${encodeURIComponent(server.id)}`);
  let generation = 0;
  let active = false;

  async function refresh(): Promise<void> {
    if (!active) return;
    const mine = ++generation;
    try {
      const data = await api.list();
      if (mine === generation) state.set({ data: { ...data, services: data.services ?? [] } });
    } catch (err) {
      if (mine === generation) state.update((s) => ({ data: s.data, error: err instanceof Error ? err.message : String(err) }));
    }
  }

  const state = writable<UpdatesState>({}, () => {
    active = true;
    let tick: number | undefined;
    let first = true;
    const stopLive = server.live.subscribe((v) => {
      if (first) tick = v.updatesTick;
      else if (v.updatesTick !== tick) {
        tick = v.updatesTick;
        if (tick !== undefined) void refresh();
      }
      first = false;
    });
    let firstChange = true;
    const stopChanges = server.changes.subscribe((c) => {
      if (!firstChange && c?.resync) void refresh();
      firstChange = false;
    });
    void refresh();
    return () => {
      active = false;
      generation++;
      stopLive();
      stopChanges();
      state.set({}); // never show a previous session's list
    };
  });

  const store: UpdatesStore = { subscribe: state.subscribe, api, refresh };
  stores.set(server.live, store);
  return store;
}
