// The update chips outside the Updates screen: rail badge, stack list and service card.
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';
import { afterEach, describe, expect, it } from 'vitest';
import type { StackSummary } from '$lib/api/types';
import { updateItem, updates, DIGEST_NEW } from '$lib/updates/fixtures';
import { installHarness, mountDetail, removeHarness, type Harness } from '../detail/detailTestKit';
import { StacksList } from '../overview/StacksList';
import { Sidebar } from '../shell/Sidebar';
import { installUpdates, type UpdatesHarness } from './updatesTestKit';

let h: UpdatesHarness | undefined;
let detail: Harness | undefined;
afterEach(async () => {
  cleanup();
  await h?.restore();
  if (detail) await removeHarness(detail);
  h = detail = undefined;
});

const stack = (name: string): StackSummary => ({
  name, path: `/srv/${name}/compose.yaml`, project: name, origin: 'managed', status: 'running', serviceCount: 1, running: 1,
  health: { healthy: 0, unhealthy: 0, starting: 0, none: 0, failed: 0 }, ports: [], libraryUpdates: 0,
});

describe('update badges', () => {
  it('counts available updates on the rail item, in its accessible name', async () => {
    h = installUpdates(updates([updateItem(), updateItem({ service: 'db', policy: 'notify' }), updateItem({ service: 'x', policy: 'off', status: 'off' })]));
    render(
      <MemoryRouter>
        <Sidebar onLogout={() => {}} current="/" stackCount={1} attention={false} onOpenPalette={() => {}} />
      </MemoryRouter>,
    );
    expect(screen.getByRole('link', { name: 'Updates' }).getAttribute('href')).toBe('/updates');
    expect((await screen.findByRole('link', { name: 'Updates, 2 available' })).textContent).toContain('2');
  });

  it('marks stack rows with their available updates', async () => {
    h = installUpdates(updates([updateItem(), updateItem({ service: 'db' })]));
    render(
      <MemoryRouter>
        <StacksList items={[stack('media'), stack('web')]} alerts={undefined} summary={undefined} query="" onQuery={() => {}} runningStacks={new Set()} reasonFor={() => undefined} acting={new Set()} onAct={() => {}} />
      </MemoryRouter>,
    );
    const chip = await screen.findByText('↑ 2');
    expect(chip.closest('[title]')!.getAttribute('title')).toBe('Updates available: jellyfin, db');
    expect(chip.closest('[data-stack]')!.getAttribute('data-stack')).toBe('media');
    expect(screen.getAllByText(/↑/)).toHaveLength(1);
  });
});

const app = (over = {}) => updateItem({ stack: 'web', service: 'app', image: 'docker.io/library/nginx:1', ...over });

function openCard(item = app(), routes: Record<string, { status?: number; body: unknown }> = {}) {
  detail = installHarness();
  detail.updatesRes = { body: updates([item]) };
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const key = `${init?.method ?? 'GET'} ${String(input)}`;
    const hit = routes[key];
    if (!hit) return original(input, init);
    detail!.fake.calls.push({ method: init?.method ?? 'GET', path: String(input), headers: new Headers(), body: undefined });
    return new Response(JSON.stringify(hit.body), { status: hit.status ?? 200, headers: { 'content-type': 'application/json' } });
  }) as typeof fetch;
  mountDetail(detail, '/stacks/web?service=app');
  return userEvent.setup();
}

describe('service card', () => {
  it('offers Update and Roll back for a manual service with an update and a kept image', async () => {
    openCard(app({ rollback: { available: true, digest: DIGEST_NEW, createdAt: '2026-10-01T09:00:00Z' } }));
    expect(await screen.findByRole('button', { name: 'Update app' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Roll back app' })).toBeTruthy();
    expect(screen.getByText('update available')).toBeTruthy();
    expect(screen.getByText(/healthcheck: yes/)).toBeTruthy();
  });

  it('shows the chip but no Update under notify, and no Roll back without a kept image', async () => {
    openCard(app({ policy: 'notify', hasHealthcheck: false }));
    expect(await screen.findByText('update available')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Update app' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Roll back app' })).toBeNull();
    expect(screen.getByText(/healthcheck: no/)).toBeTruthy();
  });

  it('says the service was rolled back', async () => {
    openCard(app({ lastRun: { result: 'rolled_back', at: '2026-10-18T06:00:00Z', opId: 'op1' } }));
    expect((await screen.findByText(/Rolled back from 444444444444/)).textContent).toBeTruthy();
  });

  it('warns after a failed rollback', async () => {
    openCard(app({ lastRun: { result: 'rollback_failed', at: '2026-10-18T06:00:00Z', opId: 'op1' } }));
    expect((await screen.findByRole('alert')).textContent).toContain('Rollback failed');
  });

  it('confirms Update all for the stack in the update dialog', async () => {
    const user = openCard();
    await user.click(await screen.findByRole('button', { name: 'Update all (1)' }));
    const dialog = within(screen.getByRole('alertdialog', { name: 'Update web' }));
    expect(dialog.getByRole('checkbox', { name: 'Auto-rollback' })).toBeTruthy();
  });

  it('changes the policy from the options menu', async () => {
    const user = openCard(app(), { 'PUT /api/stacks/web/services/app/update-policy': { body: app({ policy: 'off' }) } });
    await user.click(await screen.findByLabelText('Update options for app'));
    await user.selectOptions(screen.getByRole('combobox', { name: 'Update policy for app' }), 'off');
    await waitFor(() => expect(detail!.fake.calls.some((c) => c.method === 'PUT')).toBe(true));
  });
});
