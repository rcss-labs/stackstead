import { cleanup, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { afterEach, describe, expect, it } from 'vitest';
import { updateItem, updates } from '$lib/updates/fixtures';
import { localScope, ServerContext } from '../servers/ServerContext';
import { UpdatesScreen } from './UpdatesScreen';
import { installUpdates, type UpdatesHarness } from './updatesTestKit';

let h: UpdatesHarness;
afterEach(async () => {
  cleanup();
  await h?.restore();
});

describe('updates of a connected server', () => {
  it('shows no interval control, which only that server can change', async () => {
    const data = updates([updateItem()]);
    h = installUpdates(data, { 'GET /api/servers/p1/api/updates': { body: data } });
    render(
      <MemoryRouter>
        <ServerContext.Provider value={{ ...localScope, local: false, id: 'p1', slug: 'nas', name: 'nas' }}>
          <UpdatesScreen />
        </ServerContext.Provider>
      </MemoryRouter>,
    );
    await screen.findByText('jellyfin');
    expect(screen.queryByRole('group', { name: 'Check interval' })).toBeNull();
    expect(screen.getByText(/check interval is set on that server/i)).toBeTruthy();
  });
});
