import type { UpdateItem, UpdatesResponse } from '$lib/api/updates';

export const DIGEST_OLD = 'sha256:' + '9'.repeat(64);
export const DIGEST_NEW = 'sha256:' + '4'.repeat(64);

export const updateItem = (over: Partial<UpdateItem> = {}): UpdateItem => ({
  stack: 'media',
  service: 'jellyfin',
  image: 'docker.io/jellyfin/jellyfin:10.9',
  policy: 'manual',
  status: 'update_available',
  hasHealthcheck: true,
  current: { digest: DIGEST_OLD, created: '2026-09-30T10:00:00Z', version: '10.9.10', revision: 'a1b2c3d' },
  available: { digest: DIGEST_NEW, created: '2026-10-16T08:12:00Z', version: '10.9.11', revision: 'd4e5f6a' },
  releaseUrl: 'https://github.com/jellyfin/jellyfin/releases/tag/10.9.11',
  newerTags: { patch: '', minor: '', major: '' },
  newerTagsTruncated: false,
  tagEditable: true,
  skipped: { digest: '', tag: '' },
  checkedAt: '2026-10-18T06:00:15Z',
  errorKind: '',
  error: '',
  rollback: { available: false, digest: '', createdAt: '' },
  lastRun: null,
  ...over,
});

export const updates = (services: UpdateItem[], over: Partial<UpdatesResponse> = {}): UpdatesResponse => ({
  checking: false,
  lastRunAt: '2026-10-18T06:00:12Z',
  nextRunAt: '2026-10-18T12:07:40Z',
  intervalSeconds: 21600,
  services,
  ...over,
});
