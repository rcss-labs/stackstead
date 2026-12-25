import { useState } from 'react';
import type { ChangeDetails, ImageInfo, UpdateItem } from '$lib/api/updates';
import { newerTagList, safeUrl, shortDigest } from '$lib/updates/updates';
import { Button } from '../components/Button';
import { CopyButton } from '../components/CopyButton';
import { RelativeTime } from '../components/RelativeTime';
import styles from './Updates.module.css';
import { DOCKER_DOWN, errorText, type Updates } from './useUpdates';

const NOTES = [
  'Labels are set by the image publisher; many images have none.',
  'A new digest can be only a base-image or dependency rebuild with no app change.',
  'Created dates can be wrong (some reproducible builds report 1970).',
  'Stackstead cannot tell what changed inside the image.',
];

function Value({ info, field }: { info: ImageInfo | null | undefined; field: 'created' | 'version' | 'revision' }) {
  const value = info?.[field];
  if (!value) return <>—</>;
  return field === 'created' ? (
    <>
      <RelativeTime iso={value} /> ({new Date(value).toLocaleDateString()})
    </>
  ) : (
    <>{value}</>
  );
}

function Digest({ info, label }: { info: ImageInfo | null | undefined; label: string }) {
  if (!info?.digest) return <>—</>;
  return (
    <>
      {shortDigest(info.digest)} <CopyButton text={info.digest} variant="icon" label={label} />
    </>
  );
}

/** Everything here comes from image labels and registries: rendered as text, links only for http(s). */
function Details({ current, next, releaseUrl }: { current: ImageInfo | null; next: ImageInfo; releaseUrl?: string }) {
  const links = [
    ['Release notes', safeUrl(releaseUrl)],
    ['Website', safeUrl(next.url)],
    ['Documentation', safeUrl(next.documentation)],
  ].filter((link): link is [string, string] => link[1] !== undefined);
  return (
    <>
      <dl className={styles.changes}>
        <dt>Digest</dt>
        <dd>
          <Digest info={current} label="Copy current digest" /> → <Digest info={next} label="Copy new digest" />
        </dd>
        {(['created', 'version', 'revision'] as const).map((field) => (
          <div key={field} className={styles.pair}>
            <dt>{field[0]!.toUpperCase() + field.slice(1)}</dt>
            <dd>
              <Value info={current} field={field} /> → <Value info={next} field={field} />
            </dd>
          </div>
        ))}
        {next.title && (
          <>
            <dt>Title</dt>
            <dd>{next.title}</dd>
          </>
        )}
      </dl>
      {links.length > 0 && (
        <p className={styles.links}>
          {links.map(([label, url]) => (
            <a key={label} href={url} target="_blank" rel="noopener noreferrer">
              {label}
            </a>
          ))}
        </p>
      )}
    </>
  );
}

function NewerTag({ item, tag, level, updates, onUpdate }: { item: UpdateItem; tag: string; level: string; updates: Updates; onUpdate: (tag: string) => void }) {
  const [details, setDetails] = useState<ChangeDetails>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(false);

  async function load() {
    setLoading(true);
    setError(undefined);
    try {
      setDetails(await updates.api.changes(item.stack, item.service, tag));
    } catch (e) {
      setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }

  return (
    <li>
      <div className={styles.tagRow}>
        <span className={styles.mono}>{tag}</span>
        <span className={styles.muted}>{level}</span>
        {!details && (
          <Button variant="ghost" size="sm" loading={loading} aria-label={`Show changes for ${tag}`} onClick={() => void load()}>
            Show changes
          </Button>
        )}
        {item.policy === 'manual' && item.tagEditable && (
          <Button variant="secondary" size="sm" disabledReason={updates.dockerDown ? DOCKER_DOWN : undefined} onClick={() => onUpdate(tag)}>
            {`Update to ${tag}`}
          </Button>
        )}
      </div>
      {error && <p role="alert">{error}</p>}
      {details && <Details current={item.current} next={details} releaseUrl={details.releaseUrl} />}
    </li>
  );
}

export function ChangesPanel({ item, updates, onUpdateTag }: { item: UpdateItem; updates: Updates; onUpdateTag: (tag: string) => void }) {
  const tags = newerTagList(item);
  return (
    <section className={styles.panel} aria-label={`Changes for ${item.service}`}>
      {item.available && <Details current={item.current} next={item.available} releaseUrl={item.releaseUrl} />}
      {tags.length > 0 && (
        <>
          <h3 className={styles.subheading}>Newer version tags</h3>
          <ul className={styles.tags}>
            {tags.map(({ tag, level }) => (
              <NewerTag key={tag} item={item} tag={tag} level={level} updates={updates} onUpdate={onUpdateTag} />
            ))}
          </ul>
          {item.newerTagsTruncated && <p className={styles.muted}>The registry has more tags than were read.</p>}
          {!item.tagEditable && <p className={styles.muted}>The image is set through a variable or another file; change it in the Compose tab or .env.</p>}
        </>
      )}
      <ul className={styles.notes}>
        {NOTES.map((note) => (
          <li key={note}>{note}</li>
        ))}
      </ul>
    </section>
  );
}
