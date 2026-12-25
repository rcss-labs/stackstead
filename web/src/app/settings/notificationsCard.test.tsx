import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';
import { afterEach, describe, expect, it } from 'vitest';
import type { NotifyChannel, NotifyStatus } from '$lib/api/notifications';
import { installFakeFetch, type FakeFetch, type Routes } from '../../vitest-setup';
import { NotificationsCard } from './NotificationsCard';

let fake: FakeFetch;
afterEach(() => fake.restore());

const TG: NotifyChannel = {
  id: 1, name: 'phone', type: 'telegram', enabled: true, minSeverity: 'warning', config: { chatId: '42' },
  secrets: { botToken: { configured: true, hint: '…x9Qa' } }, lastOkAt: null, lastErrorAt: null, lastError: null, failingSince: null,
};
const HOOK: NotifyChannel = {
  ...TG, id: 2, name: 'ops', type: 'webhook', enabled: false, minSeverity: 'danger', config: { headers: ['X-Key'] },
  secrets: {
    url: { configured: true, hint: '…hook' },
    signingSecret: { configured: true, hint: '…sign' },
    headers: { 'X-Key': { configured: true, hint: '…abcd' } },
  },
  lastErrorAt: '2026-10-20T10:00:00Z', lastError: 'HTTP 404 from receiver', failingSince: '2026-10-20T10:00:00Z',
};
const STATUS: NotifyStatus = { enabled: true, channels: [], incidents: [], recent: [] };

function mount(routes: Routes = {}, list: NotifyChannel[] = [TG, HOOK], status: NotifyStatus = STATUS) {
  fake = installFakeFetch({
    'GET /api/notifications/channels': { body: list },
    'GET /api/notifications/settings': { body: { publicUrl: '' } },
    'GET /api/notifications/status': { body: status },
    ...routes,
  });
  return render(
    <MemoryRouter>
      <NotificationsCard />
    </MemoryRouter>,
  );
}
const calls = (method: string, path: string) => fake.calls.filter((c) => c.method === method && c.path === path);
const sent = async (method: string, path: string) => {
  await waitFor(() => expect(calls(method, path).length).toBeGreaterThan(0));
  return calls(method, path).at(-1)!.body;
};
const input = (scope: HTMLElement, label: string) => within(scope).getByLabelText(label) as HTMLInputElement;
const open = async (button: string) => {
  await userEvent.click(await screen.findByRole('button', { name: button }));
  return screen.findByRole('dialog');
};

describe('NotificationsCard', () => {
  it('lists channels with severity and the last error, and counts the enabled ones', async () => {
    mount();
    expect(await screen.findByText('phone')).toBeTruthy();
    expect(screen.getByText('warning+')).toBeTruthy();
    expect(screen.getByText('danger+')).toBeTruthy();
    expect(screen.getByText('HTTP 404 from receiver')).toBeTruthy();
    expect(screen.getByText('on · 1 channel')).toBeTruthy();
  });

  it('says off when no channel is enabled', async () => {
    mount({}, []);
    expect(await screen.findByText('No channels yet.')).toBeTruthy();
    expect(screen.getByText('off')).toBeTruthy();
  });

  it('adds a Telegram channel', async () => {
    mount({ 'POST /api/notifications/channels': { status: 201, body: TG } }, []);
    const dialog = await open('Add channel');
    await userEvent.type(input(dialog, 'Name'), 'phone');
    expect(input(dialog, 'Bot token').type).toBe('password');
    await userEvent.type(input(dialog, 'Bot token'), '123:fake');
    await userEvent.type(input(dialog, 'Chat id'), '-100');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await sent('POST', '/api/notifications/channels')).toEqual({
      name: 'phone', type: 'telegram', enabled: true, minSeverity: 'warning', config: { chatId: '-100' }, secrets: { botToken: '123:fake' },
    });
  });

  it('never prefills a stored secret and omits it when unchanged', async () => {
    mount({ 'PUT /api/notifications/channels/1': { body: TG } });
    const dialog = await open('Edit phone');
    expect(within(dialog).getByText('configured · …x9Qa')).toBeTruthy();
    expect(within(dialog).queryByLabelText('Bot token')).toBeNull();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await sent('PUT', '/api/notifications/channels/1')).toMatchObject({ config: { chatId: '42' }, secrets: {} });
    expect((calls('PUT', '/api/notifications/channels/1')[0].body as { secrets: object }).secrets).toEqual({});
  });

  it('sends a replaced token from an empty field', async () => {
    mount({ 'PUT /api/notifications/channels/1': { body: TG } });
    const dialog = await open('Edit phone');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Replace Bot token' }));
    expect(input(dialog, 'Bot token').value).toBe('');
    await userEvent.type(input(dialog, 'Bot token'), '9:new');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await sent('PUT', '/api/notifications/channels/1')).toMatchObject({ secrets: { botToken: '9:new' } });
  });

  it('finds chats with the stored token and fills the picked chat id', async () => {
    mount({ 'POST /api/notifications/telegram/chats': { body: [{ id: -1005, type: 'group', title: 'Home ops' }] } });
    const dialog = await open('Edit phone');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Find chat' }));
    await userEvent.click(await within(dialog).findByRole('radio', { name: /Home ops/ }));
    expect(input(dialog, 'Chat id').value).toBe('-1005');
    expect(calls('POST', '/api/notifications/telegram/chats')[0].body).toEqual({ channelId: 1 });
  });

  it('explains an empty chat list and shows the reason of a failed lookup', async () => {
    let answer = { status: 200, body: [] as unknown };
    mount({ 'POST /api/notifications/telegram/chats': () => answer }, []);
    const dialog = await open('Add channel');
    await userEvent.type(input(dialog, 'Bot token'), '123:fake');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Find chat' }));
    expect(await within(dialog).findByText(/Send any message to the bot/)).toBeTruthy();
    expect(calls('POST', '/api/notifications/telegram/chats')[0].body).toEqual({ botToken: '123:fake' });
    answer = { status: 502, body: { error: 'bot token rejected' } };
    await userEvent.click(within(dialog).getByRole('button', { name: 'Find chat' }));
    expect(await within(dialog).findByText('bot token rejected')).toBeTruthy();
  });

  it('tests unsaved values from the dialog and shows the channel error', async () => {
    mount({ 'POST /api/notifications/test': { status: 502, body: { error: 'Bad Request: chat not found' } } });
    const dialog = await open('Edit phone');
    await userEvent.clear(input(dialog, 'Chat id'));
    await userEvent.type(input(dialog, 'Chat id'), '7');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Send test' }));
    expect(await within(dialog).findByText('Bad Request: chat not found')).toBeTruthy();
    expect(calls('POST', '/api/notifications/test')[0].body).toEqual({
      channelId: 1, name: 'phone', type: 'telegram', config: { chatId: '7' }, secrets: {},
    });
  });

  it('sends a test for a saved channel from its row', async () => {
    mount({ 'POST /api/notifications/test': { body: { ok: true } } });
    await userEvent.click(await screen.findByRole('button', { name: 'Send test to phone' }));
    expect(await screen.findByText('Test sent')).toBeTruthy();
    expect(calls('POST', '/api/notifications/test')[0].body).toMatchObject({ channelId: 1, type: 'telegram', secrets: {} });
  });

  it('switches a channel off without touching its secrets', async () => {
    mount({ 'PUT /api/notifications/channels/1': { body: { ...TG, enabled: false } } });
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Enable phone' }));
    expect(await sent('PUT', '/api/notifications/channels/1')).toEqual({
      name: 'phone', type: 'telegram', enabled: false, minSeverity: 'warning', config: { chatId: '42' }, secrets: {},
    });
  });

  it('keeps stored header values, sends new ones and can remove the signing secret', async () => {
    mount({ 'PUT /api/notifications/channels/2': { body: HOOK } });
    const dialog = await open('Edit ops');
    expect(input(dialog, 'Header 1 value').value).toBe('');
    expect(input(dialog, 'Header 1 value').placeholder).toBe('configured · …abcd');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Add header' }));
    await userEvent.type(input(dialog, 'Header 2 name'), 'X-Env');
    await userEvent.type(input(dialog, 'Header 2 value'), 'lab');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Remove Signing secret' }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await sent('PUT', '/api/notifications/channels/2')).toEqual({
      name: 'ops', type: 'webhook', enabled: false, minSeverity: 'danger',
      config: { headers: ['X-Key', 'X-Env'] }, secrets: { signingSecret: '', headers: { 'X-Env': 'lab' } },
    });
  });

  it('generates a signing secret that can be copied, and warns about plain http to a public host', async () => {
    mount({ 'POST /api/notifications/channels': { status: 201, body: HOOK } }, []);
    const dialog = await open('Add channel');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Webhook' }));
    await userEvent.type(input(dialog, 'Name'), 'ops');
    const url = input(dialog, 'URL');
    expect(url.type).toBe('password');
    await userEvent.type(url, 'http://192.168.1.5/hook');
    expect(within(dialog).queryByText(/not encrypted/)).toBeNull();
    await userEvent.clear(url);
    await userEvent.type(url, 'http://example.com/hook');
    expect(within(dialog).getByText(/not encrypted/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Generate' }));
    const secret = input(dialog, 'Signing secret').value;
    expect(secret).toMatch(/^[\w-]{43}$/);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await sent('POST', '/api/notifications/channels')).toMatchObject({
      type: 'webhook', config: { headers: [] }, secrets: { url: 'http://example.com/hook', signingSecret: secret },
    });
  });

  it('shows a validation error from the server on save', async () => {
    mount({ 'POST /api/notifications/channels': { status: 422, body: { error: 'invalid', fields: [{ field: 'name', message: 'already in use' }] } } }, []);
    const dialog = await open('Add channel');
    await userEvent.type(input(dialog, 'Name'), 'phone');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await within(dialog).findByText(/already in use/)).toBeTruthy();
  });

  it('says which stored secrets another server needs again, for a test and a save', async () => {
    const message = 'enter it again or remove it: the URL points to another server';
    const refused = {
      status: 422,
      body: { error: 'x', fields: [{ field: 'secrets.signingSecret', message }, { field: 'secrets.headers.X-Key', message }] },
    };
    mount({ 'POST /api/notifications/test': refused, 'PUT /api/notifications/channels/2': refused });
    const dialog = await open('Edit ops');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Replace URL' }));
    await userEvent.type(input(dialog, 'URL'), 'https://other.lan/hook');
    for (const button of ['Send test', 'Save']) {
      await userEvent.click(within(dialog).getByRole('button', { name: button }));
      expect(await within(dialog).findByText('Signing secret, Header X-Key: ' + message)).toBeTruthy();
      expect(dialog.textContent).not.toContain('secrets.');
      const value = input(dialog, 'Header 1 value');
      expect(value.getAttribute('aria-invalid')).toBe('true');
      expect(document.getElementById(value.getAttribute('aria-describedby')!)!.textContent).toContain(message);
    }
    // The secret can still be replaced or removed, and a corrected field loses its mark.
    expect(within(dialog).getByRole('button', { name: 'Remove Signing secret' })).toBeTruthy();
    await userEvent.type(input(dialog, 'Header 1 value'), 'n');
    expect(input(dialog, 'Header 1 value').getAttribute('aria-invalid')).toBeNull();
  });

  it('confirms before deleting a channel', async () => {
    mount({ 'DELETE /api/notifications/channels/1': { status: 204 } });
    await userEvent.click(await screen.findByRole('button', { name: 'Delete phone' }));
    expect(calls('DELETE', '/api/notifications/channels/1')).toHaveLength(0);
    await userEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete channel' }));
    await sent('DELETE', '/api/notifications/channels/1');
  });

  it('saves the public URL and shows why it was refused', async () => {
    mount({ 'PUT /api/notifications/settings': { status: 422, body: { error: 'invalid', fields: [{ field: 'publicUrl', message: 'must be http or https' }] } } });
    const url = (await screen.findByLabelText('Public URL')) as HTMLInputElement;
    await waitFor(() => expect(url.disabled).toBe(false));
    await userEvent.type(url, 'ftp://x{Enter}');
    expect(await screen.findByText(/must be http or https/)).toBeTruthy();
    expect(calls('PUT', '/api/notifications/settings')[0].body).toEqual({ publicUrl: 'ftp://x' });
  });

  it('lists recent deliveries with the channel name and error', async () => {
    mount({}, [TG], { ...STATUS, recent: [{ at: '2026-10-20T10:00:00Z', channelId: 1, type: 'open', kind: 'unhealthy', stack: 'media', ok: false, error: 'timeout' }] });
    await userEvent.click(await screen.findByText('Recent deliveries'));
    const row = (await screen.findByText(/timeout/)).closest('li')!;
    expect(row.textContent).toContain('phone');
    expect(row.textContent).toContain('media');
  });
});
