import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it } from 'vitest';
import { installFakeFetch, type FakeFetch, type Routes } from '../../vitest-setup';
import { rulesBody } from '../../lib/notifications/testRules';
import { AlertRulesCard } from './AlertRulesCard';

let fake: FakeFetch;
afterEach(() => fake.restore());

function mount(routes: Routes = {}) {
  fake = installFakeFetch({
    'GET /api/notifications/rules': { body: rulesBody({ unhealthy: { graceSeconds: 300 } }) },
    ...routes,
  });
  return render(<AlertRulesCard />);
}
const row = async (name: string) => (await screen.findByRole('rowheader', { name: new RegExp(`^${name}`) })).closest('tr')!;
const field = (scope: HTMLElement, name: string) => within(scope).getByRole('textbox', { name }) as HTMLInputElement;
const puts = (kind: string) => fake.calls.filter((c) => c.method === 'PUT' && c.path === `/api/notifications/rules/global/${kind}`);

describe('AlertRulesCard', () => {
  it('shows effective values and marks opt-in kinds', async () => {
    mount();
    expect(field(await row('unhealthy'), 'unhealthy grace').value).toBe('5m');
    expect(field(await row('unhealthy'), 'unhealthy flap window').value).toBe('30m');
    expect(field(await row('disk_low'), 'disk_low free percent').value).toBe('10');
    expect(field(await row('disk_low'), 'disk_low free GiB').value).toBe('5');
    expect(within(await row('parse_error')).getByText('off by default')).toBeTruthy();
    expect(within(await row('op_failed')).queryByRole('textbox')).toBeNull();
    expect(screen.queryByRole('rowheader', { name: /check_down|cert_expiring|mount_problem/ })).toBeNull();
  });

  it('saves an edited field together with the fields already changed', async () => {
    mount({ 'PUT /api/notifications/rules/global/unhealthy': { body: {} } });
    const input = field(await row('unhealthy'), 'unhealthy recovery');
    await userEvent.clear(input);
    await userEvent.type(input, '90s{Enter}');
    await waitFor(() => expect(puts('unhealthy')).toHaveLength(1));
    expect(puts('unhealthy')[0].body).toEqual({ graceSeconds: 300, recoveryHoldSeconds: 90 });
  });

  it('refuses a value it cannot read without sending it', async () => {
    mount();
    const input = field(await row('unhealthy'), 'unhealthy grace');
    await userEvent.clear(input);
    await userEvent.type(input, 'soon{Enter}');
    expect(input.getAttribute('aria-invalid')).toBe('true');
    expect(puts('unhealthy')).toHaveLength(0);
  });

  it('offers Reset only on changed fields and drops the field', async () => {
    mount({ 'PUT /api/notifications/rules/global/unhealthy': { body: {} } });
    const tr = await row('unhealthy');
    expect(within(tr).getAllByRole('button', { name: /^Reset/ })).toHaveLength(1);
    await userEvent.click(within(tr).getByRole('button', { name: 'Reset unhealthy grace' }));
    await waitFor(() => expect(puts('unhealthy')).toHaveLength(1));
    expect(puts('unhealthy')[0].body).toEqual({});
  });

  it('toggles a kind and shows the server refusal', async () => {
    mount({ 'PUT /api/notifications/rules/global/parse_error': { status: 422, body: { error: 'nope' } } });
    await userEvent.click(within(await row('parse_error')).getByRole('checkbox', { name: 'parse_error enabled' }));
    expect(await screen.findByText('nope')).toBeTruthy();
    expect(puts('parse_error')[0].body).toEqual({ enabled: true });
  });
});
