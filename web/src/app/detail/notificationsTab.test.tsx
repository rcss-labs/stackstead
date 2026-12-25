import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import type { StackNotifications } from '$lib/api/notifications';
import { resolveDetailLocation } from '$lib/stacks/detailLocation';
import { effective, rulesBody } from '../../lib/notifications/testRules';
import { installFakeFetch, type Routes } from '../../vitest-setup';
import { installHarness, mountDetail, removeHarness, stackDetail, type Harness } from './detailTestKit';

const DATA: StackNotifications = {
  stack: {
    unhealthy: { fields: {}, effective: effective('unhealthy', { source: { enabled: 'global' } }) },
    op_failed: { fields: { enabled: false }, effective: effective('op_failed', { enabled: false, source: { enabled: 'stack' } }) },
  },
  services: {
    app: { unhealthy: { fields: { graceSeconds: 600 }, effective: effective('unhealthy', { graceSeconds: 600, source: { graceSeconds: 'service' } }) } },
    db: { unhealthy: { fields: {}, effective: effective('unhealthy', { source: { enabled: 'stack' } }) } },
    gone: { unhealthy: { fields: { enabled: false }, effective: effective('unhealthy', { enabled: false }), orphaned: true } },
  },
};

let h: Harness;
let extra: ReturnType<typeof installFakeFetch>;

beforeEach(() => {
  h = installHarness();
});
afterEach(async () => {
  extra?.restore();
  await removeHarness(h);
});

/** Layers the notification routes over the harness's fake backend. */
function mount(path = '/stacks/web?tab=notifications', routes: Routes = {}, enabled = true) {
  const base = globalThis.fetch;
  extra = installFakeFetch({
    'GET /api/stacks/web/notifications': { body: DATA },
    'GET /api/notifications/rules': { body: rulesBody() },
    'GET /api/notifications/status': { body: { enabled, channels: [], incidents: [], recent: [] } },
    ...routes,
  });
  const notify = globalThis.fetch;
  globalThis.fetch = ((input, init) => (String(input).includes('notifications') ? notify(input, init) : base(input, init))) as typeof fetch;
  const view = mountDetail(h, path);
  return { ...view, restoreBase: () => (globalThis.fetch = base) };
}
const cell = (name: string) => screen.findByRole('button', { name });
const call = (method: string, path: string) => extra.calls.filter((c) => c.method === method && c.path === path);

describe('Stack notifications', () => {
  it('has a rail item with the number of overrides that opens the grid', async () => {
    mount('/stacks/web');
    const rail = await screen.findByRole('navigation', { name: 'Services' });
    const item = await within(rail).findByRole('button', { name: /Notifications 3/ });
    await userEvent.click(item);
    expect(await screen.findByRole('table')).toBeTruthy();
    expect(screen.getByTestId('location').textContent).toBe('/stacks/web?tab=notifications');
  });

  it('labels inherited and overridden cells', async () => {
    mount();
    expect(await cell('unhealthy for the stack: on, inherited from global')).toBeTruthy();
    expect(await cell('op_failed for the stack: off, override')).toBeTruthy();
    expect(await cell('unhealthy for app: on, override')).toBeTruthy();
    expect(await cell('unhealthy for db: on, inherited from stack')).toBeTruthy();
    expect(screen.getByRole('rowheader', { name: /gone.*orphaned/ })).toBeTruthy();
    expect(screen.queryByRole('button', { name: /^op_failed for app/ })).toBeNull();
  });

  it('saves an override from the keyboard with only the set fields', async () => {
    mount(undefined, { 'PUT /api/stacks/web/services/db/notifications/unhealthy': { body: {} } });
    (await cell('unhealthy for db: on, inherited from stack')).focus();
    await userEvent.keyboard('{Enter}');
    const dialog = await screen.findByRole('dialog');
    await userEvent.selectOptions(within(dialog).getByLabelText('Enabled'), 'off');
    await userEvent.type(within(dialog).getByLabelText('Grace'), '10m');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(call('PUT', '/api/stacks/web/services/db/notifications/unhealthy')).toHaveLength(1));
    expect(call('PUT', '/api/stacks/web/services/db/notifications/unhealthy')[0].body).toEqual({ enabled: false, graceSeconds: 600 });
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  });

  it('clears an override', async () => {
    mount(undefined, { 'DELETE /api/stacks/web/notifications/op_failed': { status: 204 } });
    await userEvent.click(await cell('op_failed for the stack: off, override'));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Clear override' }));
    await waitFor(() => expect(call('DELETE', '/api/stacks/web/notifications/op_failed')).toHaveLength(1));
  });

  it('removes the rows of a service that left the compose file', async () => {
    mount(undefined, { 'DELETE /api/stacks/web/services/gone/notifications/unhealthy': { status: 204 } });
    await userEvent.click(await screen.findByRole('button', { name: 'Remove overrides of gone' }));
    await waitFor(() => expect(call('DELETE', '/api/stacks/web/services/gone/notifications/unhealthy')).toHaveLength(1));
  });

  it('says notifications are off and links to Settings', async () => {
    mount(undefined, {}, false);
    expect(await screen.findByText('Notifications are off. Add a channel in Settings.')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Open notification settings' }).getAttribute('href')).toBe('/settings/notifications');
  });

  it('is not part of a connected server', () => {
    const query = new URLSearchParams('tab=notifications');
    const detail = stackDetail();
    expect(resolveDetailLocation(query, detail, true, true).item).toEqual({ kind: 'notifications' });
    expect(resolveDetailLocation(query, detail, true, false).item).toEqual({ kind: 'service', name: 'app' });
  });
});
