// The controls shared by a row of the Updates screen and a service card.
import type { UpdateItem, UpdatePolicy } from '$lib/api/updates';
import { newerTagList } from '$lib/updates/updates';
import { Button } from '../components/Button';
import { DOCKER_DOWN, type Updates } from './useUpdates';

export function PolicySelect({ item, updates, className }: { item: UpdateItem; updates: Updates; className?: string }) {
  return (
    <select
      className={className}
      aria-label={`Update policy for ${item.service}`}
      value={item.policy}
      disabled={updates.isBusy(item)}
      onChange={(event) => {
        const policy = event.target.value as UpdatePolicy;
        void updates.act(item, () => updates.api.setPolicy(item.stack, item.service, policy));
      }}
    >
      <option value="off">Off</option>
      <option value="notify">Notify</option>
      <option value="manual">Manual</option>
    </select>
  );
}

/** Skip the offered digest (or, with none, the newest offered tag), or undo an earlier skip. */
export function SkipButton({ item, updates }: { item: UpdateItem; updates: Updates }) {
  const busy = updates.isBusy(item);
  if (item.skipped?.digest || item.skipped?.tag) {
    return (
      <Button variant="ghost" size="sm" loading={busy} aria-label={`Stop skipping ${item.service}`} onClick={() => void updates.act(item, () => updates.api.unskip(item.stack, item.service))}>
        Stop skipping
      </Button>
    );
  }
  const digest = item.status === 'update_available' ? item.available?.digest : undefined;
  const tag = newerTagList(item)[0]?.tag;
  if (!digest && !tag) return null;
  return (
    <Button
      variant="ghost"
      size="sm"
      loading={busy}
      aria-label={`Skip ${item.service}`}
      onClick={() => void updates.act(item, () => updates.api.skip(item.stack, item.service, digest ? { digest } : { tag }))}
    >
      Skip
    </Button>
  );
}

export function UpdateButtons({ item, updates, onUpdate, onRollback }: { item: UpdateItem; updates: Updates; onUpdate: () => void; onRollback: () => void }) {
  const reason = updates.dockerDown ? DOCKER_DOWN : undefined;
  return (
    <>
      {item.status === 'update_available' && item.policy === 'manual' && (
        <Button variant="primary" size="sm" aria-label={`Update ${item.service}`} disabledReason={reason} onClick={onUpdate}>
          Update
        </Button>
      )}
      {item.rollback?.available && (
        <Button variant="secondary" size="sm" aria-label={`Roll back ${item.service}`} disabledReason={reason} onClick={onRollback}>
          Roll back
        </Button>
      )}
    </>
  );
}
