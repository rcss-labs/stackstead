import { Link } from 'react-router';
import type { StorageImage, StorageKindTotals } from '$lib/api/types';
import { formatBytes } from '$lib/format';
import { deleteDisabledReason, imagePath, knownTime, sizeText, type PageView } from '$lib/storage/storage';
import { Button } from '../components/Button';
import { RelativeTime } from '../components/RelativeTime';
import { Tag } from '../components/Tag';
import { useServer } from '../servers/ServerContext';
import styles from './StorageTable.module.css';
import { StorageCell, StorageRow } from './StorageTable';
import { UsedBy } from './UsedBy';

const shortId = (id: string) => id.replace(/^sha256:/, '').slice(0, 12);

/** A protected image reads like a protected volume, which also fits the status column. */
export const imageStatusText = (image: StorageImage) =>
  image.containers.length ? 'in use' : image.protection ? 'unused · protected' : image.dangling ? 'dangling' : 'no containers';

function ProtectionNote({ image }: { image: StorageImage }) {
  const { href } = useServer();
  if (!image.protection) return null;
  const { stack } = image.protection;
  return (
    <p className={styles.protection}>
      kept to roll back stack <Link to={href(`/stacks/${encodeURIComponent(stack)}`)}>{stack}</Link>
    </p>
  );
}

export function ImageRows({ page, totals, dockerDown, onDelete }: { page: PageView<StorageImage>; totals: StorageKindTotals; dockerDown: boolean; onDelete: (image: StorageImage) => void }) {
  const { href } = useServer();
  return (
    <>
      {page.rows.map((image) => {
        const path = imagePath(image.id);
        const status = imageStatusText(image);
        const firstUser = image.containers[0]?.name ?? image.declaredBy[0]?.stack ?? '—';
        const unique = image.size !== null && image.sharedSize !== null ? `unique ≈ ${formatBytes(Math.max(0, image.size - image.sharedSize))}` : undefined;
        return (
          <StorageRow key={image.id}>
            <StorageCell>
              <div className={styles.refs}>
                {image.tags.length ? (
                  image.tags.map((tag) =>
                    path ? (
                      <Link key={tag} className={styles.tag} to={href(path)}>
                        {tag}
                      </Link>
                    ) : (
                      <span key={tag} className={styles.tag}>
                        {tag}
                      </span>
                    ),
                  )
                ) : path ? (
                  <Link className={styles.mono} to={href(path)}>{`<none> ${shortId(image.id)}`}</Link>
                ) : (
                  <span className={styles.mono}>{`<none> ${shortId(image.id)}`}</span>
                )}
              </div>
              <span className={styles.sub}>{`${status} · ${firstUser}`}</span>
              <div className={styles.created}>{knownTime(image.created) ? <>Created <RelativeTime iso={image.created} /></> : '—'}</div>
              <ProtectionNote image={image} />
            </StorageCell>
            <StorageCell place="end" mono title={unique}>
              {sizeText(image.size, totals.refreshing)}
            </StorageCell>
            <StorageCell place="desktop">
              <UsedBy consumers={image.containers} declarations={image.declaredBy} />
            </StorageCell>
            <StorageCell place="desktop">
              <Tag tone={image.dangling && !image.protection ? 'warning' : 'muted'}>{status}</Tag>
            </StorageCell>
            <StorageCell place="action">
              {!image.protection && (
                <Button variant="danger" size="sm" disabledReason={deleteDisabledReason(image, dockerDown)} onClick={() => onDelete(image)}>
                  Delete
                </Button>
              )}
            </StorageCell>
          </StorageRow>
        );
      })}
    </>
  );
}
