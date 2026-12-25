import { useState } from 'react';
import type { UpdateItem } from '$lib/api/updates';
import { shortDigest } from '$lib/updates/updates';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { errorText, type Updates } from './useUpdates';

/** Mounted while open, so a reopened dialog never shows an earlier refusal. */
export function RollbackDialog({ item, updates, onClose }: { item: UpdateItem; updates: Updates; onClose: () => void }) {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string>();

  async function confirm() {
    setPending(true);
    setError(undefined);
    try {
      updates.started(await updates.api.rollback(item.stack, item.service));
      onClose();
    } catch (e) {
      setError(errorText(e));
      setPending(false);
    }
  }

  return (
    <ConfirmDialog
      open
      title={`Roll back ${item.service}?`}
      message={`${item.service} is recreated from the previous image ${shortDigest(item.rollback?.digest)}.`}
      confirmLabel="Roll back"
      pending={pending}
      onConfirm={() => void confirm()}
      onCancel={onClose}
    >
      {error && <p role="alert">{error}</p>}
    </ConfirmDialog>
  );
}
