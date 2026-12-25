import { describe, expect, it } from 'vitest';
import { updateItem } from './fixtures';
import { availableCount, executionOrder, loginCommand, matchesChip, safeUrl, statusTags, updatableServices, updatesByStack } from './updates';

const texts = (item: ReturnType<typeof updateItem>) => statusTags(item).map((t) => t.text);

describe('statusTags', () => {
  it('names each status in words', () => {
    expect(texts(updateItem())).toEqual(['update available']);
    expect(texts(updateItem({ status: 'up_to_date', available: null }))).toEqual(['up to date']);
    expect(texts(updateItem({ status: 'pinned' }))).toEqual(['pinned, not checked']);
    expect(texts(updateItem({ status: 'build_only' }))).toEqual(['build only']);
    expect(texts(updateItem({ status: 'local_only' }))).toEqual(['local image']);
    expect(texts(updateItem({ status: 'library' }))).toEqual(['library']);
    expect(texts(updateItem({ status: 'something_new' }))).toEqual(['something new']);
  });

  it('shows the newest newer tag, and the error kind with its message as the title', () => {
    expect(texts(updateItem({ status: 'up_to_date', newerTags: { patch: '', minor: '10.10', major: '11.0' } }))).toEqual(['newer: 11.0']);
    const [tag] = statusTags(updateItem({ status: 'error', errorKind: 'not_found', error: 'manifest unknown' }));
    expect(tag).toMatchObject({ text: 'not found', tone: 'danger', title: 'manifest unknown' });
  });

  it('does not advertise a newer tag that is skipped', () => {
    const newerTags = { patch: '', minor: '10.10', major: '11.0' };
    expect(texts(updateItem({ status: 'up_to_date', newerTags, skipped: { digest: '', tag: '11.0' } }))).toEqual(['newer: 10.10']);
  });

  it('counts a service that has not been checked yet as not checked', () => {
    const item = updateItem({ status: 'unchecked', available: null });
    expect(texts(item)).toEqual(['not checked yet']);
    expect(matchesChip(item, 'unchecked')).toBe(true);
  });

  it('says what each registry error means', () => {
    const label = (errorKind: string) => texts(updateItem({ status: 'error', errorKind }))[0];
    expect(['auth', 'not_found', 'rate_limited', 'network', 'protocol'].map(label)).toEqual([
      'login needed',
      'not found',
      'rate limited',
      'registry unreachable',
      'registry error',
    ]);
  });

  it('keeps the earlier result beside a rate limit', () => {
    expect(texts(updateItem({ errorKind: 'rate_limited', error: 'try later' }))).toEqual(['update available', 'rate limited']);
  });
});

describe('chips and counts', () => {
  const items = [
    updateItem(),
    updateItem({ service: 'b', status: 'up_to_date', newerTags: { patch: '1.0.1', minor: '', major: '' } }),
    updateItem({ service: 'c', status: 'error', errorKind: 'auth' }),
    updateItem({ service: 'd', status: 'library' }),
    updateItem({ service: 'e', stack: 'web', policy: 'notify' }),
  ];

  it('filters by chip', () => {
    const names = (chip: Parameters<typeof matchesChip>[1]) => items.filter((i) => matchesChip(i, chip)).map((i) => i.service);
    expect(names('available')).toEqual(['jellyfin', 'e']);
    expect(names('newer')).toEqual(['b']);
    expect(names('errors')).toEqual(['c']);
    expect(names('unchecked')).toEqual(['d']);
    expect(names('all')).toHaveLength(5);
  });

  it('counts notify and manual updates for the badge, but updates only manual ones', () => {
    expect(availableCount([...items, updateItem({ policy: 'off' })])).toBe(2);
    expect(updatableServices(items).map((i) => i.service)).toEqual(['jellyfin']);
    expect(updatesByStack(items)).toEqual(new Map([['media', ['jellyfin']], ['web', ['e']]]));
  });
});

describe('safeUrl', () => {
  it('keeps only http and https', () => {
    expect(safeUrl('https://example.com/a')).toBe('https://example.com/a');
    expect(safeUrl('http://example.com')).toBe('http://example.com');
    for (const bad of ['javascript:alert(1)', 'data:text/html,x', '//example.com', 'ftp://x', '', undefined]) expect(safeUrl(bad)).toBeUndefined();
  });
});

describe('executionOrder', () => {
  const deps: Record<string, string[]> = { web: ['api'], api: ['db'], db: [] };
  it('puts dependencies first, ties by name', () => {
    expect(executionOrder(['web', 'db', 'api'], (s) => deps[s])).toEqual(['db', 'api', 'web']);
    expect(executionOrder(['web', 'db'], (s) => deps[s])).toEqual(['db', 'web']);
    expect(executionOrder(['b', 'a'], () => undefined)).toEqual(['a', 'b']);
  });
});

describe('loginCommand', () => {
  it('names a registry host only when it is a plain host name', () => {
    expect(loginCommand('ghcr.io/o/r:v1')).toBe('sudo -u stackstead -H docker login ghcr.io');
    expect(loginCommand('docker.io/library/nginx:1')).toBe('sudo -u stackstead -H docker login');
    expect(loginCommand('evil$(reboot).io/x')).toBe('sudo -u stackstead -H docker login');
  });
});
