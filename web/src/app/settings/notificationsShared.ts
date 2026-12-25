import { ApiError } from '$lib/api/client';
import type { ChannelRequest, ChannelTestRequest, NotifyChannel } from '$lib/api/notifications';

const LABELS: Record<string, string> = {
  name: 'Name',
  'config.chatId': 'Chat id',
  'config.headers': 'Headers',
  'secrets.botToken': 'Bot token',
  'secrets.url': 'URL',
  'secrets.signingSecret': 'Signing secret',
};
export const HEADER_FIELD = 'secrets.headers.';

const labelOf = (field: string) => (field.startsWith(HEADER_FIELD) ? `Header ${field.slice(HEADER_FIELD.length)}` : (LABELS[field] ?? field));

/** The server's message per field it refused. */
export function fieldErrorsOf(e: unknown): Record<string, string> {
  return e instanceof ApiError ? Object.fromEntries(e.fields.map((f) => [f.field, f.message])) : {};
}

/** The server's reason, naming the fields when the request failed validation; fields refused for the same reason share it. */
export function messageOf(e: unknown): string {
  if (e instanceof ApiError && e.fields.length > 0) {
    const byMessage = new Map<string, string[]>();
    for (const f of e.fields) byMessage.set(f.message, [...(byMessage.get(f.message) ?? []), labelOf(f.field)]);
    return [...byMessage].map(([message, fields]) => `${fields.join(', ')}: ${message}`).join('; ');
  }
  return e instanceof Error ? e.message : String(e);
}

/** A stored channel as a request that keeps every secret. */
export function requestOf({ name, type, enabled, minSeverity, config }: NotifyChannel): ChannelRequest {
  return { name, type, enabled, minSeverity, config, secrets: {} };
}

export function testBodyOf(channel: NotifyChannel): ChannelTestRequest {
  const { id, name, type, config } = channel;
  return { channelId: id, name, type, config, secrets: {} };
}
