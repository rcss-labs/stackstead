import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { describe, expect, it, vi } from 'vitest';
import type { IssueCard as IssueCardData } from '$lib/dashboard/issues';
import { localScope, ServerContext } from '../servers/ServerContext';
import { IssueCard } from './IssueCard';

const card: IssueCardData = {
  id: 'n', kind: 'notify_failing', tone: 'warning', pulse: false, title: 'Notifications are failing', message: 'phone failing',
  primary: { label: 'Open settings', kind: 'navigate', href: '/settings/notifications' },
};

describe('IssueCard on a connected server', () => {
  it('offers no Settings link, which only this server has', () => {
    render(
      <MemoryRouter>
        <ServerContext.Provider value={{ ...localScope, local: false, href: (path) => `/s/x${path}` }}>
          <IssueCard card={card} acting={false} onAct={vi.fn()} />
        </ServerContext.Provider>
      </MemoryRouter>,
    );
    expect(screen.queryByRole('link', { name: 'Open settings' })).toBeNull();
  });
});
