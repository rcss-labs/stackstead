// Image update centre endpoints. Kept out of createApi so the eager entry does not carry them.
import { request } from './client';
import type { Operation } from './types';

export type UpdatePolicy = 'off' | 'notify' | 'manual';

export interface ImageInfo {
  digest: string;
  created?: string | null;
  version?: string;
  revision?: string;
  title?: string;
  url?: string;
  documentation?: string;
}

export interface NewerTags {
  patch: string;
  minor: string;
  major: string;
}

/** One service of GET /api/updates. Text that comes from a registry or image label is untrusted. */
export interface UpdateItem {
  stack: string;
  service: string;
  image: string;
  policy: UpdatePolicy;
  /** off, pinned, build_only, not_deployed, local_only, library, unchecked, up_to_date, update_available, skipped, error. */
  status: string;
  hasHealthcheck: boolean | null;
  /** The longest the health gate waits; null or absent when the server cannot tell. */
  healthTimeoutSeconds?: number | null;
  current: ImageInfo | null;
  available: ImageInfo | null;
  releaseUrl?: string;
  newerTags?: NewerTags | null;
  newerTagsTruncated?: boolean;
  tagEditable?: boolean;
  skipped?: { digest: string; tag: string } | null;
  checkedAt?: string | null;
  errorKind?: string;
  error?: string;
  rollback?: { available: boolean; digest: string; createdAt: string } | null;
  lastRun?: { result: string; at: string; opId: string } | null;
}

export interface UpdatesResponse {
  checking: boolean;
  lastRunAt: string | null;
  nextRunAt: string | null;
  intervalSeconds: number;
  services: UpdateItem[];
}

export interface ServiceTarget {
  service: string;
  /** Empty: same tag, new digest. */
  tag?: string;
}

export interface UpdateRequest {
  services: ServiceTarget[];
  autoRollback: boolean;
  /** Compose file hash; required when a target changes the tag. */
  hash?: string;
}

export type ChangeDetails = ImageInfo & { releaseUrl?: string };

const seg = encodeURIComponent;

/** `base` is '' for this server, '/api/servers/{id}' for a connected one. */
export function createUpdatesApi(base: string) {
  const call = <T>(method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown) =>
    request<T>(method, base + path, body).then((r) => r.data);
  const service = (stack: string, name: string) => `/api/stacks/${seg(stack)}/services/${seg(name)}`;
  return {
    list: () => call<UpdatesResponse>('GET', '/api/updates'),
    check: (stack?: string) => call<unknown>('POST', '/api/updates/check', stack ? { stack } : {}),
    saveInterval: (intervalSeconds: number) => call<unknown>('PUT', '/api/updates/settings', { intervalSeconds }),
    changes: (stack: string, name: string, tag: string) => call<ChangeDetails>('GET', `${service(stack, name)}/changes?tag=${seg(tag)}`),
    preview: (stack: string, req: UpdateRequest) => call<{ content: string; hash: string }>('POST', `/api/stacks/${seg(stack)}/updates/preview`, req),
    update: (stack: string, req: UpdateRequest) => call<Operation>('POST', `/api/stacks/${seg(stack)}/updates`, req),
    rollback: (stack: string, name: string) => call<Operation>('POST', `${service(stack, name)}/rollback`, {}),
    setPolicy: (stack: string, name: string, policy: UpdatePolicy) => call<UpdateItem>('PUT', `${service(stack, name)}/update-policy`, { policy }),
    skip: (stack: string, name: string, what: { digest?: string; tag?: string }) => call<UpdateItem>('PUT', `${service(stack, name)}/update-skip`, what),
    unskip: (stack: string, name: string) => call<UpdateItem>('DELETE', `${service(stack, name)}/update-skip`),
  };
}

export type UpdatesApi = ReturnType<typeof createUpdatesApi>;
