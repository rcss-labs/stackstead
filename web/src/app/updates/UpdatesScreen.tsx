import { Fragment, useState } from 'react';
import { Link } from 'react-router';
import type { ServiceTarget, UpdateItem } from '$lib/api/updates';
import { CHIPS, loginCommand, matchesChip, newerTagList, shortDigest, updatableServices, type ChipId } from '$lib/updates/updates';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { Chip } from '../components/Chip';
import { CopyButton } from '../components/CopyButton';
import { PanelLabel } from '../components/PanelLabel';
import { RelativeTime } from '../components/RelativeTime';
import { Segmented } from '../components/Segmented';
import { Spinner } from '../components/Spinner';
import { useServer } from '../servers/ServerContext';
import { ChangesPanel } from './ChangesPanel';
import { RollbackDialog } from './RollbackDialog';
import { PolicySelect, SkipButton, UpdateButtons } from './RowActions';
import { StatusTags } from './StatusTags';
import { UpdateDialog } from './UpdateDialog';
import styles from './Updates.module.css';
import { DOCKER_DOWN, errorText, useUpdates, type Updates } from './useUpdates';
import { toasts } from '$lib/stores/toasts';

const INTERVALS = [
  { value: '0', label: 'Off' },
  { value: '3600', label: '1h' },
  { value: '21600', label: '6h' },
  { value: '43200', label: '12h' },
  { value: '86400', label: '24h' },
];

const COLUMNS = ['Service', 'Image', 'Status', 'Current → Available', 'Policy', 'Actions'];

type Run = { stack: string; targets: ServiceTarget[] };

function until(iso: string): string {
  const minutes = Math.round((new Date(iso).getTime() - Date.now()) / 60_000);
  if (minutes < 1) return 'soon';
  return minutes < 60 ? `in ${minutes}m` : `in ${Math.round(minutes / 60)}h`;
}

function Versions({ item }: { item: UpdateItem }) {
  const side = (info: UpdateItem['current']) =>
    info?.digest ? (
      <span className={styles.side} title={info.created ? new Date(info.created).toLocaleString() : undefined}>
        {shortDigest(info.digest)}
        {info.created && (
          <span className={styles.muted}>
            {' '}
            <RelativeTime iso={info.created} />
          </span>
        )}
      </span>
    ) : (
      <>—</>
    );
  return (
    <>
      {side(item.current)}
      {item.available && (
        <>
          {' '}
          <span className={styles.side}>→ {side(item.available)}</span>
        </>
      )}
    </>
  );
}

function Row({ item, updates, onRun, onRollback }: { item: UpdateItem; updates: Updates; onRun: (run: Run) => void; onRollback: (item: UpdateItem) => void }) {
  const [open, setOpen] = useState(false);
  const run = (tag?: string) => onRun({ stack: item.stack, targets: [tag ? { service: item.service, tag } : { service: item.service }] });
  const hasChanges = Boolean(item.available) || newerTagList(item).length > 0;
  return (
    <>
      <div role="row" aria-label={`${item.stack} ${item.service}`} className={styles.row}>
        <div role="cell" className={`${styles.mono} ${styles.service}`}>
          {item.service}
        </div>
        <div role="cell" className={`${styles.mono} ${styles.image}`} title={item.image}>
          {/* A long reference wraps after a slash or the tag colon rather than inside a name. */}
          {item.image.split(/(?<=[/:])/).map((part, index) => (
            <Fragment key={index}>
              {part}
              <wbr />
            </Fragment>
          ))}
        </div>
        <div role="cell" className={styles.status}>
          <StatusTags item={item} />
        </div>
        <div role="cell" className={`${styles.mono} ${styles.versions}`}>
          <Versions item={item} />
        </div>
        <div role="cell">
          <PolicySelect item={item} updates={updates} className={styles.policy} />
        </div>
        <div role="cell" className={styles.actions}>
          {hasChanges && (
            <Button variant="ghost" size="sm" aria-label={`Changes for ${item.service}`} aria-expanded={open} onClick={() => setOpen(!open)}>
              Changes
            </Button>
          )}
          <UpdateButtons item={item} updates={updates} onUpdate={() => run()} onRollback={() => onRollback(item)} />
          <SkipButton item={item} updates={updates} />
        </div>
      </div>
      {open && hasChanges && (
        <div role="row">
          <div role="cell" aria-colspan={COLUMNS.length}>
            <ChangesPanel item={item} updates={updates} onUpdateTag={run} />
          </div>
        </div>
      )}
    </>
  );
}

/** Registries that currently refuse checks, with what to do about it. */
function RegistryProblems({ items }: { items: UpdateItem[] }) {
  const problems = new Map<string, UpdateItem>();
  for (const item of items) {
    if (item.errorKind === 'rate_limited' || item.errorKind === 'auth') problems.set(`${item.image.split('/')[0]} ${item.errorKind}`, item);
  }
  return (
    <>
      {[...problems].map(([key, item]) => (
        <Banner key={key} kind="warning" title={`${item.image.split('/')[0]}: ${item.errorKind === 'auth' ? 'login needed' : 'rate limited'}`}>
          {item.error}
          {item.errorKind === 'auth' && (
            <p className={styles.command}>
              <code>{loginCommand(item.image)}</code> <CopyButton text={loginCommand(item.image)} variant="icon" label="Copy login command" />
            </p>
          )}
        </Banner>
      ))}
    </>
  );
}

export function UpdatesScreen() {
  const server = useServer();
  const updates = useUpdates();
  const { href } = server;
  const { data, error, dockerDown } = updates;
  const [chip, setChip] = useState<ChipId>('all');
  const [search, setSearch] = useState('');
  const [run, setRun] = useState<Run>();
  const [rollback, setRollback] = useState<UpdateItem>();
  const [asking, setAsking] = useState(false);
  const items = data?.services ?? [];
  const needle = search.trim().toLowerCase();
  const shown = items.filter((i) => matchesChip(i, chip) && `${i.stack} ${i.service} ${i.image}`.toLowerCase().includes(needle));
  const stacks = [...new Set(shown.map((i) => i.stack))];
  const checking = data?.checking === true;

  async function send(request: () => Promise<unknown>) {
    try {
      await request();
    } catch (e) {
      toasts.push({ kind: 'danger', message: errorText(e) });
    }
    await updates.store.refresh();
  }

  async function checkNow() {
    setAsking(true);
    await send(() => updates.api.check());
    setAsking(false);
  }

  return (
    <section className={styles.page} aria-labelledby="updates-heading">
      <header className={styles.head}>
        <div className={styles.headText}>
          <h1 id="updates-heading" className={styles.title}>
            Updates
          </h1>
          {data && (
            <p className={styles.lead}>
              {checking ? (
                <>
                  <Spinner label="Checking for updates" /> <span>checking…</span>
                </>
              ) : (
                <>
                  {data.lastRunAt ? (
                    <>
                      checked <RelativeTime iso={data.lastRunAt} />
                    </>
                  ) : (
                    'not checked yet'
                  )}
                  {data.intervalSeconds === 0 ? ' · automatic checks off' : data.nextRunAt && ` · next ${until(data.nextRunAt)}`}
                </>
              )}
            </p>
          )}
        </div>
        <Button variant="primary" loading={asking} disabledReason={checking ? 'A check is running' : undefined} onClick={() => void checkNow()}>
          Check now
        </Button>
      </header>

      {error && (
        <div className={styles.failure}>
          <Banner kind="danger" title="Could not load updates">
            {error}
          </Banner>
          <Button variant="secondary" onClick={() => void updates.store.refresh()}>
            Retry
          </Button>
        </div>
      )}
      {dockerDown && (
        <Banner kind="warning" title={DOCKER_DOWN}>
          Showing the stored results; actions are disabled.
        </Banner>
      )}
      {!data && !error && <Spinner />}

      {data && (
        <>
          <RegistryProblems items={items} />
          <div className={styles.toolbar}>
            <div role="group" aria-label="Filter updates" className={styles.chips}>
              {CHIPS.map((c) => (
                <Chip key={c.id} pressed={c.id === chip} count={items.filter((i) => matchesChip(i, c.id)).length} onClick={() => setChip(c.id)}>
                  {c.label}
                </Chip>
              ))}
            </div>
            <input type="search" className={styles.search} aria-label="Search updates" placeholder="Search updates" value={search} onChange={(e) => setSearch(e.target.value)} />
          </div>

          {stacks.length === 0 && <p className={styles.muted}>{items.length === 0 ? 'No services yet.' : 'No services match the current filter.'}</p>}
          {stacks.map((stack) => {
            const all = updatableServices(items.filter((i) => i.stack === stack));
            return (
              <section key={stack} className={styles.card} aria-label={`Stack ${stack}`}>
                <header className={styles.groupHead}>
                  <h2 className={styles.groupTitle}>
                    <Link to={href(`/stacks/${encodeURIComponent(stack)}`)}>{stack}</Link>
                  </h2>
                  {all.length > 0 && (
                    <Button
                      variant="secondary"
                      size="sm"
                      disabledReason={dockerDown ? DOCKER_DOWN : undefined}
                      onClick={() => setRun({ stack, targets: all.map((i) => ({ service: i.service })) })}
                    >
                      {`Update all (${all.length})`}
                    </Button>
                  )}
                </header>
                <div role="table" aria-label={`Services of ${stack}`}>
                  <div role="row" className={`${styles.row} ${styles.columns}`}>
                    {COLUMNS.map((c) => (
                      <div key={c} role="columnheader">
                        <PanelLabel as="div">{c}</PanelLabel>
                      </div>
                    ))}
                  </div>
                  {shown
                    .filter((i) => i.stack === stack)
                    .map((i) => (
                      <Row key={i.service} item={i} updates={updates} onRun={setRun} onRollback={setRollback} />
                    ))}
                </div>
              </section>
            );
          })}

          <section className={styles.settings} aria-label="Check settings">
            {server.local ? (
              <>
                <span>Check every</span>
                <Segmented
                  label="Check interval"
                  size="sm"
                  options={INTERVALS}
                  value={String(data.intervalSeconds)}
                  onChange={(value) => void send(() => updates.api.saveInterval(Number(value)))}
                />
              </>
            ) : (
              <span>The check interval is set on that server.</span>
            )}
            <p className={styles.muted}>
              Private registries use the login of the service user: <code>sudo -u stackstead -H docker login &lt;registry&gt;</code>. Logging in to Docker Hub raises its rate limits.
            </p>
          </section>
        </>
      )}

      {run && <UpdateDialog stack={run.stack} targets={run.targets} items={items} updates={updates} onClose={() => setRun(undefined)} />}
      {rollback && <RollbackDialog item={rollback} updates={updates} onClose={() => setRollback(undefined)} />}
    </section>
  );
}
