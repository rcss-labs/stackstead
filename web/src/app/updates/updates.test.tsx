import { act, cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it } from 'vitest';
import { updateItem, updates, DIGEST_NEW } from '$lib/updates/fixtures';
import { mountAt } from '../containers/containersTestKit';
import { findRoute } from '../routes';
import { installUpdates, type UpdatesHarness } from './updatesTestKit';

let h: UpdatesHarness;
afterEach(async () => {
  cleanup();
  await h?.restore();
});

const row = (name: string) => screen.getByRole('row', { name });
const findRow = (name: string) => screen.findByRole('row', { name });

const many = () =>
  updates([
    updateItem(),
    updateItem({ service: 'db', image: 'docker.io/library/postgres:16.1', status: 'up_to_date', available: null, newerTags: { patch: '16.2', minor: '16.2', major: '17.0' } }),
    updateItem({ service: 'proxy', status: 'pinned', current: null, available: null }),
    updateItem({ stack: 'web', service: 'app', policy: 'notify' }),
    updateItem({ stack: 'web', service: 'cache', status: 'error', available: null, errorKind: 'auth', error: 'log in first', image: 'ghcr.io/o/cache:1' }),
  ]);

describe('Updates screen', () => {
  it('shows the chips with counts, groups by stack and names each status', async () => {
    h = installUpdates(many());
    mountAt('/updates');
    await findRow('media jellyfin');
    expect(screen.getByRole('heading', { level: 1, name: 'Updates' })).toBeTruthy();
    const chips = within(screen.getByRole('group', { name: 'Filter updates' }));
    expect(chips.getByRole('button', { name: 'All5' })).toBeTruthy();
    expect(chips.getByRole('button', { name: 'Available2' })).toBeTruthy();
    expect(chips.getByRole('button', { name: 'Newer tags1' })).toBeTruthy();
    expect(chips.getByRole('button', { name: 'Errors1' })).toBeTruthy();
    expect(chips.getByRole('button', { name: 'Not checked1' })).toBeTruthy();
    expect(within(row('media proxy')).getByText('pinned, not checked')).toBeTruthy();
    expect(within(row('media db')).getByText('newer: 17.0')).toBeTruthy();
    expect(within(row('web cache')).getByText('login needed').closest('[title]')!.getAttribute('title')).toBe('log in first');
    expect(within(screen.getByRole('region', { name: 'Stack media' })).getByRole('link', { name: 'media' }).getAttribute('href')).toBe('/stacks/media');
    // Notify is shown but not updatable here.
    expect(within(row('web app')).queryByRole('button', { name: 'Update app' })).toBeNull();
    expect(within(screen.getByRole('region', { name: 'Stack media' })).getByRole('button', { name: 'Update all (1)' })).toBeTruthy();
    expect(within(screen.getByRole('region', { name: 'Stack web' })).queryByRole('button', { name: /Update all/ })).toBeNull();
    expect(screen.getByText('sudo -u stackstead -H docker login ghcr.io')).toBeTruthy();
  });

  it('filters by chip and search, and pressed state follows the chip', async () => {
    h = installUpdates(many());
    mountAt('/updates');
    await findRow('media jellyfin');
    const user = userEvent.setup();
    const errors = screen.getByRole('button', { name: 'Errors1' });
    await user.click(errors);
    expect(errors.getAttribute('aria-pressed')).toBe('true');
    expect(screen.queryByRole('row', { name: 'media jellyfin' })).toBeNull();
    expect(row('web cache')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: 'All5' }));
    await user.type(screen.getByRole('searchbox', { name: 'Search updates' }), 'postgres');
    expect(row('media db')).toBeTruthy();
    expect(screen.queryByRole('row', { name: 'web app' })).toBeNull();
  });

  it('changes the policy with PUT and refetches', async () => {
    h = installUpdates(undefined, { 'PUT /api/stacks/media/services/jellyfin/update-policy': { body: updateItem({ policy: 'off' }) } });
    mountAt('/updates');
    await findRow('media jellyfin');
    const before = await h.settledReads();
    await userEvent.setup().selectOptions(screen.getByRole('combobox', { name: 'Update policy for jellyfin' }), 'off');
    await waitFor(() => expect(h.calls('GET', '/api/updates')).toHaveLength(before + 1));
    expect(h.calls('PUT', '/api/stacks/media/services/jellyfin/update-policy')[0]!.body).toEqual({ policy: 'off' });
  });

  it('skips the offered digest and can stop skipping', async () => {
    h = installUpdates(undefined, {
      'PUT /api/stacks/media/services/jellyfin/update-skip': { body: updateItem({ status: 'skipped' }) },
      'DELETE /api/stacks/media/services/jellyfin/update-skip': { body: updateItem() },
    });
    mountAt('/updates');
    await findRow('media jellyfin');
    const user = userEvent.setup();
    h.data = updates([updateItem({ status: 'skipped', available: null, skipped: { digest: DIGEST_NEW, tag: '' } })]);
    await user.click(screen.getByRole('button', { name: 'Skip jellyfin' }));
    expect(h.calls('PUT', '/api/stacks/media/services/jellyfin/update-skip')[0]!.body).toEqual({ digest: DIGEST_NEW });
    await user.click(await screen.findByRole('button', { name: 'Stop skipping jellyfin' }));
    expect(h.calls('DELETE', '/api/stacks/media/services/jellyfin/update-skip')).toHaveLength(1);
  });

  it('confirms a roll back and opens its operation', async () => {
    h = installUpdates(updates([updateItem({ rollback: { available: true, digest: 'sha256:' + '7'.repeat(64), createdAt: '2026-10-01T09:00:00Z' } })]), {
      'POST /api/stacks/media/services/jellyfin/rollback': { status: 202, body: { id: 'op7', stack: 'media', action: 'rollback', state: 'running', startedAt: '2026-10-18T06:00:00Z' } },
    });
    mountAt('/updates');
    await findRow('media jellyfin');
    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: 'Roll back jellyfin' }));
    const dialog = screen.getByRole('alertdialog', { name: 'Roll back jellyfin?' });
    expect(h.calls('POST', '/api/stacks/media/services/jellyfin/rollback')).toHaveLength(0);
    await user.click(within(dialog).getByRole('button', { name: 'Roll back' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/stacks/media?tab=operations&op=op7'));
  });

  it('shows the changes with copyable digests, honesty notes and only http links', async () => {
    h = installUpdates(
      updates([updateItem({ available: { digest: DIGEST_NEW, version: '10.9.11', title: '<img src=x>', url: 'javascript:alert(1)', documentation: 'https://docs.example.com' } })]),
    );
    mountAt('/updates');
    await findRow('media jellyfin');
    await userEvent.setup().click(screen.getByRole('button', { name: 'Changes for jellyfin' }));
    const panel = within(screen.getByRole('region', { name: 'Changes for jellyfin' }));
    expect(panel.getByRole('link', { name: 'Release notes' }).getAttribute('rel')).toBe('noopener noreferrer');
    expect(panel.getByRole('link', { name: 'Documentation' }).getAttribute('href')).toBe('https://docs.example.com');
    expect(panel.getAllByRole('link')).toHaveLength(2);
    expect(panel.getByText('<img src=x>')).toBeTruthy();
    expect(panel.getByText('Stackstead cannot tell what changed inside the image.')).toBeTruthy();
    expect(panel.getByText('Labels are set by the image publisher; many images have none.')).toBeTruthy();
    expect(panel.getByRole('button', { name: 'Copy new digest' })).toBeTruthy();
  });

  it('never links a non-http release URL', async () => {
    h = installUpdates(updates([updateItem({ releaseUrl: 'javascript:alert(1)' })]));
    mountAt('/updates');
    await findRow('media jellyfin');
    await userEvent.setup().click(screen.getByRole('button', { name: 'Changes for jellyfin' }));
    expect(within(screen.getByRole('region', { name: 'Changes for jellyfin' })).queryByRole('link')).toBeNull();
  });

  it('loads newer-tag details only when asked, and offers Update to <tag>', async () => {
    h = installUpdates(many(), { 'GET /api/stacks/media/services/db/changes?tag=17.0': { body: { digest: DIGEST_NEW, version: '17.0-build', releaseUrl: 'https://example.com/17' } } });
    mountAt('/updates');
    await findRow('media db');
    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: 'Changes for db' }));
    expect(h.fake.calls.some((c) => c.path.includes('/changes'))).toBe(false);
    await user.click(screen.getByRole('button', { name: 'Show changes for 17.0' }));
    expect(await screen.findByText(/17\.0-build/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Update to 16.2' })).toBeTruthy();
    await user.click(screen.getByRole('button', { name: 'Update to 17.0' }));
    expect(screen.getByRole('alertdialog', { name: 'Update media' })).toBeTruthy();
  });

  it('says why a variable image cannot be updated to a newer tag', async () => {
    h = installUpdates(updates([updateItem({ tagEditable: false, newerTags: { patch: '', minor: '10.10', major: '' } })]));
    mountAt('/updates');
    await findRow('media jellyfin');
    await userEvent.setup().click(screen.getByRole('button', { name: 'Changes for jellyfin' }));
    expect(screen.queryByRole('button', { name: 'Update to 10.10' })).toBeNull();
    expect(screen.getByText(/change it in the Compose tab or \.env/)).toBeTruthy();
  });

  it('disables Check now while checking and refetches on an updates event', async () => {
    h = installUpdates(updates([updateItem()], { checking: true }));
    mountAt('/updates');
    await findRow('media jellyfin');
    expect(screen.getByRole('button', { name: 'Check now' }).getAttribute('aria-disabled')).toBe('true');
    expect(screen.getByText('checking…')).toBeTruthy();
    h.data = updates([updateItem({ service: 'fresh' })]);
    await act(async () => h.announce());
    await findRow('media fresh');
    expect(screen.getByRole('button', { name: 'Check now' }).getAttribute('aria-disabled')).toBeNull();
  });

  it('checks now and saves the interval', async () => {
    h = installUpdates(undefined, {
      'POST /api/updates/check': { status: 202, body: { checking: true } },
      'PUT /api/updates/settings': { body: { intervalSeconds: 0 } },
    });
    mountAt('/updates');
    await findRow('media jellyfin');
    const user = userEvent.setup();
    await user.click(screen.getByRole('button', { name: 'Check now' }));
    expect(h.calls('POST', '/api/updates/check')).toHaveLength(1);
    const interval = within(screen.getByRole('group', { name: 'Check interval' }));
    expect(interval.getByRole('button', { name: '6h' }).getAttribute('aria-pressed')).toBe('true');
    await user.click(interval.getByRole('button', { name: 'Off' }));
    expect(h.calls('PUT', '/api/updates/settings')[0]!.body).toEqual({ intervalSeconds: 0 });
  });

  it('keeps stored results but disables actions when Docker is unreachable', async () => {
    h = installUpdates(updates([updateItem({ current: null, hasHealthcheck: null })]), {
      'GET /api/status': { body: { docker: 'unavailable', compose: '2.29.0', events: 'connected', metricsDegraded: false } },
    });
    mountAt('/updates');
    await findRow('media jellyfin');
    await waitFor(() => expect(screen.getByRole('button', { name: 'Update jellyfin' }).getAttribute('title')).toBe('Docker is unreachable'));
    expect(within(row('media jellyfin')).getByText('—', { exact: false })).toBeTruthy();
  });

  it('reports a failed load and retries', async () => {
    h = installUpdates(undefined, { 'GET /api/updates': { status: 503, body: { error: 'database is unavailable' } } });
    mountAt('/updates');
    expect((await screen.findByRole('alert')).textContent).toContain('database is unavailable');
    const before = await h.settledReads();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(h.calls('GET', '/api/updates')).toHaveLength(before + 1));
  });

  it('opens under a connected server too', () => {
    expect(findRoute('/s/mini/updates')?.path).toBe('/updates');
  });
});
