import { ApiError } from '$lib/api/client';
import type { ChannelRequest, ChannelTestRequest, NotifyChannel } from '$lib/api/notifications';

/** The server's reason, with the field it names when the request failed validation. */
export function messageOf(e: unknown): string {
  if (e instanceof ApiError && e.fields.length > 0) return e.fields.map((f) => `${f.field}: ${f.message}`).join('; ');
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
