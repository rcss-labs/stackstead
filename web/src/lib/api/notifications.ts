// DTOs and calls for /api/notifications. These routes are this server's only: a connected server refuses them.
import { request } from './client';

export type NotifyKind =
  | 'unhealthy'
  | 'restart_loop'
  | 'op_failed'
  | 'disk_low'
  | 'docker_disconnected'
  | 'metrics_degraded'
  | 'parse_error'
  | 'backup_failed'
  | 'backup_partial';
export type ChannelType = 'telegram' | 'webhook';
export type MinSeverity = 'danger' | 'warning' | 'info';
export type RuleSource = 'default' | 'global' | 'stack' | 'service';

/** A field that is absent or null is inherited. */
export interface NotifyRuleFields {
  enabled?: boolean | null;
  graceSeconds?: number | null;
  recoveryHoldSeconds?: number | null;
  flapCount?: number | null;
  flapWindowSeconds?: number | null;
  restartThreshold?: number | null;
  diskFreePercent?: number | null;
  diskFreeBytes?: number | null;
}
export type RuleField = keyof NotifyRuleFields;

export type NotifyEffective = { [F in RuleField]-?: NonNullable<NotifyRuleFields[F]> } & {
  source: Partial<Record<string, RuleSource>>;
};

export interface NotifyRules {
  defaults: Partial<Record<NotifyKind, NotifyEffective>>;
  global: Partial<Record<NotifyKind, NotifyRuleFields>>;
}

export interface NotifyCell {
  fields: NotifyRuleFields;
  effective: NotifyEffective;
  /** The service is no longer in the compose file. */
  orphaned?: boolean;
}
export type NotifyCells = Partial<Record<NotifyKind, NotifyCell>>;
export interface StackNotifications {
  stack: NotifyCells;
  services: Record<string, NotifyCells>;
}

export interface SecretInfo {
  configured: boolean;
  hint?: string;
}

export interface NotifyChannel {
  id: number;
  name: string;
  type: ChannelType;
  enabled: boolean;
  minSeverity: MinSeverity;
  config: { chatId?: string; headers?: string[] };
  secrets: {
    botToken?: SecretInfo;
    url?: SecretInfo;
    signingSecret?: SecretInfo;
    headers?: Record<string, SecretInfo>;
  };
  lastOkAt: string | null;
  lastErrorAt: string | null;
  lastError: string | null;
  failingSince: string | null;
}

/** Secrets are write-only: an omitted one keeps the stored value and "" clears an optional one. */
export interface ChannelSecrets {
  botToken?: string;
  url?: string;
  signingSecret?: string;
  headers?: Record<string, string>;
}

export interface ChannelRequest {
  name: string;
  type: ChannelType;
  enabled: boolean;
  minSeverity: MinSeverity;
  config: { chatId?: string; headers?: string[] };
  secrets: ChannelSecrets;
}

export interface ChannelTestRequest {
  channelId?: number;
  name?: string;
  type: ChannelType;
  config: ChannelRequest['config'];
  secrets: ChannelSecrets;
}

export interface TelegramChat {
  id: number;
  type: string;
  title: string;
}

export interface NotifyDelivery {
  at: string;
  channelId: number;
  type: string;
  kind?: string;
  stack?: string;
  ok: boolean;
  error?: string;
}

export interface NotifyStatus {
  enabled: boolean;
  channels: unknown[];
  incidents: unknown[];
  recent: NotifyDelivery[];
}

export interface NotifySettings {
  publicUrl: string;
}

const BASE = '/api/notifications';
const get = <T>(path: string) => request<T>('GET', path).then((r) => r.data);
const post = <T>(path: string, body: unknown) => request<T>('POST', path, body).then((r) => r.data);
const put = <T>(path: string, body: unknown) => request<T>('PUT', path, body).then((r) => r.data);
const del = (path: string) => request<void>('DELETE', path).then((r) => r.data);

const stackPath = (stack: string) => `/api/stacks/${encodeURIComponent(stack)}`;
const overridePath = (stack: string, service: string | undefined, kind: string) =>
  `${stackPath(stack)}${service === undefined ? '' : `/services/${encodeURIComponent(service)}`}/notifications/${kind}`;

export const notificationsApi = {
  channels: () => get<NotifyChannel[]>(`${BASE}/channels`),
  createChannel: (body: ChannelRequest) => post<NotifyChannel>(`${BASE}/channels`, body),
  updateChannel: (id: number, body: ChannelRequest) => put<NotifyChannel>(`${BASE}/channels/${id}`, body),
  deleteChannel: (id: number) => del(`${BASE}/channels/${id}`),
  test: (body: ChannelTestRequest) => post<{ ok: boolean }>(`${BASE}/test`, body),
  telegramChats: (body: { botToken?: string; channelId?: number }) => post<TelegramChat[]>(`${BASE}/telegram/chats`, body),
  settings: () => get<NotifySettings>(`${BASE}/settings`),
  saveSettings: (body: NotifySettings) => put<NotifySettings>(`${BASE}/settings`, body),
  rules: () => get<NotifyRules>(`${BASE}/rules`),
  saveGlobalRule: (kind: NotifyKind, fields: NotifyRuleFields) => put<unknown>(`${BASE}/rules/global/${kind}`, fields),
  status: () => get<NotifyStatus>(`${BASE}/status`),
  stack: (stack: string) => get<StackNotifications>(`${stackPath(stack)}/notifications`),
  saveOverride: (stack: string, service: string | undefined, kind: NotifyKind, fields: NotifyRuleFields) =>
    put<unknown>(overridePath(stack, service, kind), fields),
  clearOverride: (stack: string, service: string | undefined, kind: NotifyKind) => del(overridePath(stack, service, kind)),
};
