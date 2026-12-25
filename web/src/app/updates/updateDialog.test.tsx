import { cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it } from 'vitest';
import { updateItem, updates } from '$lib/updates/fixtures';
import { mountAt } from '../containers/containersTestKit';
import { installUpdates, type UpdatesHarness } from './updatesTestKit';

let h: UpdatesHarness;
afterEach(async () => {
  cleanup();
  await h?.restore();
});

const two = () => updates([updateItem({ service: 'db', hasHealthcheck: false, image: 'docker.io/library/postgres:16.1' }), updateItem()]);
const started = { status: 202, body: { id: 'op9', stack: 'media', action: 'update', state: 'running', startedAt: '2026-10-18T06:00:00Z' } };

async function openAll(routes: Parameters<typeof installUpdates>[1] = {}, data = two()) {
  h = installUpdates(data, routes);
  mountAt('/updates');
  const user = userEvent.setup();
  await user.click(await screen.findByRole('button', { name: /^Update all/ }));
  return { user, dialog: () => within(screen.getByRole('alertdialog', { name: 'Update media' })) };
}

describe('update dialog', () => {
  it('lists services in depends_on order with their gate lines, and posts with auto-rollback on', async () => {
    const { user, dialog } = await openAll({ 'POST /api/stacks/media/updates': started });
    const list = dialog().getByRole('list', { name: 'Services in update order' });
    await waitFor(() => expect(within(list).getAllByRole('listitem').map((li) => li.querySelector('strong')!.textContent)).toEqual(['db', 'jellyfin']));
    const [db, jellyfin] = within(list).getAllByRole('listitem');
    expect(db!.textContent).toContain('No healthcheck: only checks that the container keeps running for 10 seconds');
    expect(jellyfin!.textContent).toContain('Waits for healthcheck');
    expect((dialog().getByRole('checkbox', { name: 'Auto-rollback' }) as HTMLInputElement).checked).toBe(true);
    await user.click(dialog().getByRole('button', { name: 'Update' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/stacks/media?tab=operations&op=op9'));
    expect(h.calls('POST', '/api/stacks/media/updates')[0]!.body).toEqual({ services: [{ service: 'db' }, { service: 'jellyfin' }], autoRollback: true });
  });

  it('says how long the healthcheck may take when the server knows', async () => {
    const data = updates([
      updateItem({ service: 'db', healthTimeoutSeconds: 180 }),
      updateItem({ healthTimeoutSeconds: 95 }),
      updateItem({ service: 'web', healthTimeoutSeconds: null }),
    ]);
    const { dialog } = await openAll({}, data);
    const text = (name: string) => dialog().getByText(name, { selector: 'strong' }).closest('li')!.textContent;
    expect(text('db')).toContain('Waits for healthcheck (up to 3m)');
    expect(text('jellyfin')).toContain('Waits for healthcheck (up to 1m 35s)');
    expect(text('web')).toMatch(/Waits for healthcheck$/);
  });

  it('mentions the order only when several services update', async () => {
    const { dialog, user } = await openAll({}, updates([updateItem()]));
    expect(dialog().getByText('Pulls and recreates this service.')).toBeTruthy();
    await user.click(dialog().getByRole('button', { name: 'Cancel' }));
    h.data = two();
    h.announce();
    await user.click(await screen.findByRole('button', { name: 'Update all (2)' }));
    expect(dialog().getByText('Pulls and recreates 2 services, one at a time in this order.')).toBeTruthy();
  });

  it('sends autoRollback false when unchecked and keeps a refusal in the dialog', async () => {
    const { user, dialog } = await openAll({ 'POST /api/stacks/media/updates': { status: 409, body: { error: 'another operation is running' } } });
    await user.click(dialog().getByRole('checkbox', { name: 'Auto-rollback' }));
    await user.click(dialog().getByRole('button', { name: 'Update' }));
    expect((await dialog().findByRole('alert')).textContent).toContain('another operation is running');
    expect(h.calls('POST', '/api/stacks/media/updates')[0]!.body).toMatchObject({ autoRollback: false });
    expect(screen.getByTestId('location').textContent).toBe('/updates');
  });

  it('previews the compose diff for a tag change and sends the file hash', async () => {
    h = installUpdates(updates([updateItem({ newerTags: { patch: '', minor: '10.10', major: '' } })]), {
      'POST /api/stacks/media/updates/preview': { body: { content: 'services:\n  jellyfin:\n    image: jellyfin/jellyfin:10.10\n', hash: 'h1' } },
      'POST /api/stacks/media/updates': started,
    });
    mountAt('/updates');
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Changes for jellyfin' }));
    await user.click(screen.getByRole('button', { name: 'Update to 10.10' }));
    const dialog = within(screen.getByRole('alertdialog', { name: 'Update media' }));
    expect(await dialog.findByRole('group', { name: 'Changes to compose.yaml' })).toBeTruthy();
    expect(dialog.getByRole('list', { name: 'Services in update order' }).textContent).toContain('10.10');
    await user.click(dialog.getByRole('button', { name: 'Update' }));
    await waitFor(() => expect(h.calls('POST', '/api/stacks/media/updates')).toHaveLength(1));
    const body = { services: [{ service: 'jellyfin', tag: '10.10' }], autoRollback: true, hash: 'h1' };
    expect(h.calls('POST', '/api/stacks/media/updates/preview')[0]!.body).toEqual(body);
    expect(h.calls('POST', '/api/stacks/media/updates')[0]!.body).toEqual(body);
  });

  it('does not let a tag change start without its diff', async () => {
    h = installUpdates(updates([updateItem({ newerTags: { patch: '', minor: '10.10', major: '' } })]), {
      'POST /api/stacks/media/updates/preview': { status: 409, body: { error: 'compose file changed' } },
    });
    mountAt('/updates');
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Changes for jellyfin' }));
    await user.click(screen.getByRole('button', { name: 'Update to 10.10' }));
    const dialog = within(screen.getByRole('alertdialog', { name: 'Update media' }));
    expect((await dialog.findByRole('alert')).textContent).toContain('compose file changed');
    expect(dialog.getByRole('button', { name: 'Update' }).getAttribute('aria-disabled')).toBe('true');
  });
});
