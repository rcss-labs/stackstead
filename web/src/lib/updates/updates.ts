// Pure rules of the image update screens.
import type { NewerTags, UpdateItem } from '$lib/api/updates';
import { formatDuration } from '$lib/format';

export interface StatusTag {
  text: string;
  tone: 'muted' | 'info' | 'warning' | 'danger' | 'success';
  title?: string;
}

const STATUS: Record<string, [string, StatusTag['tone']]> = {
  up_to_date: ['up to date', 'success'],
  update_available: ['update available', 'info'],
  pinned: ['pinned, not checked', 'muted'],
  build_only: ['build only', 'muted'],
  local_only: ['local image', 'muted'],
  not_deployed: ['not deployed', 'muted'],
  library: ['library', 'muted'],
  off: ['off', 'muted'],
  skipped: ['skipped', 'muted'],
  unchecked: ['not checked yet', 'muted'],
};

const ERRORS: Record<string, string> = {
  auth: 'login needed',
  not_found: 'not found',
  rate_limited: 'rate limited',
  network: 'registry unreachable',
  protocol: 'registry error',
};

const words = (slug: string) => slug.replaceAll('_', ' ');

/** The newer version tags, newest class first, each tag once. */
export function newerTagList(item: Pick<UpdateItem, 'newerTags'>): { tag: string; level: keyof NewerTags }[] {
  const out: { tag: string; level: keyof NewerTags }[] = [];
  for (const level of ['major', 'minor', 'patch'] as const) {
    const tag = item.newerTags?.[level];
    if (tag && !out.some((o) => o.tag === tag)) out.push({ tag, level });
  }
  return out;
}

export function statusTags(item: UpdateItem): StatusTag[] {
  const error: StatusTag | undefined = item.errorKind
    ? { text: ERRORS[item.errorKind] ?? words(item.errorKind), tone: item.errorKind === 'rate_limited' ? 'warning' : 'danger', title: item.error }
    : undefined;
  if (item.status === 'error') return [error ?? { text: 'error', tone: 'danger', title: item.error }];
  const newest = newerTagList(item).find((n) => n.tag !== item.skipped?.tag);
  const [text, tone] = STATUS[item.status] ?? [words(item.status), 'muted'];
  const main: StatusTag = newest && item.status === 'up_to_date' ? { text: `newer: ${newest.tag}`, tone: 'info' } : { text, tone };
  return error ? [main, error] : [main];
}

export const CHIPS = [
  { id: 'all', label: 'All' },
  { id: 'available', label: 'Available' },
  { id: 'newer', label: 'Newer tags' },
  { id: 'errors', label: 'Errors' },
  { id: 'unchecked', label: 'Not checked' },
] as const;
export type ChipId = (typeof CHIPS)[number]['id'];

const UNCHECKED = new Set(['pinned', 'build_only', 'local_only', 'off', 'library', 'unchecked']);

export function matchesChip(item: UpdateItem, chip: ChipId): boolean {
  switch (chip) {
    case 'available':
      return item.status === 'update_available';
    case 'newer':
      return newerTagList(item).length > 0;
    case 'errors':
      return item.status === 'error' || Boolean(item.errorKind);
    case 'unchecked':
      return UNCHECKED.has(item.status);
    default:
      return true;
  }
}

const counted = (item: UpdateItem) => item.status === 'update_available' && item.policy !== 'off';

export const availableCount = (items: readonly UpdateItem[]) => items.filter(counted).length;

/** What "Update all" covers. */
export const updatableServices = (items: readonly UpdateItem[]) => items.filter((i) => i.status === 'update_available' && i.policy === 'manual');

export function updatesByStack(items: readonly UpdateItem[]): Map<string, string[]> {
  const out = new Map<string, string[]>();
  for (const i of items.filter(counted)) out.set(i.stack, [...(out.get(i.stack) ?? []), i.service]);
  return out;
}

export const shortDigest = (digest: string | undefined) => (digest ?? '').replace(/^sha256:/, '').slice(0, 12);

/** Registry and label values are untrusted: only http(s) URLs become links. */
export const safeUrl = (url: string | undefined): string | undefined => (url && /^https?:\/\//i.test(url) ? url : undefined);

/** The order the server updates in: dependencies first, ties by name. */
export function executionOrder(services: readonly string[], depsOf: (service: string) => readonly string[] | undefined): string[] {
  const pending = [...services].sort();
  const deps = new Map(pending.map((s) => [s, depsOf(s) ?? []]));
  const out: string[] = [];
  while (pending.length) {
    const ready = pending.findIndex((s) => !deps.get(s)!.some((d) => pending.includes(d) && d !== s));
    out.push(...pending.splice(Math.max(0, ready), 1)); // a cycle falls back to name order
  }
  return out;
}

/** "3m", "1m 35s", "45s". */
export const timeoutText = (seconds: number) => formatDuration(seconds * 1000).replace(/ 0s$/, '');

/** The command is meant to be pasted into a shell, so only a plain host name is put in it. */
export function loginCommand(image: string): string {
  const host = image.split('/')[0]!;
  const named = /^[A-Za-z0-9.-]+(:\d+)?$/.test(host) && /[.:]/.test(host) && host !== 'docker.io';
  return `sudo -u stackstead -H docker login${named ? ` ${host}` : ''}`;
}
