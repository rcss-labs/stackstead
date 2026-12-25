import { useId, useState, type FormEvent } from 'react';
import {
  notificationsApi as api,
  type ChannelRequest,
  type ChannelSecrets,
  type ChannelType,
  type MinSeverity,
  type NotifyChannel,
  type SecretInfo,
  type TelegramChat,
} from '$lib/api/notifications';
import { Banner } from '../components/Banner';
import { Button } from '../components/Button';
import { CopyButton } from '../components/CopyButton';
import { Dialog } from '../components/Dialog';
import { Field } from '../components/Field';
import { ListEditor } from '../components/ListEditor';
import { Segmented } from '../components/Segmented';
import styles from './NotificationsCard.module.css';
import { fieldErrorsOf, HEADER_FIELD, messageOf } from './notificationsShared';

const TYPES = [
  { value: 'telegram', label: 'Telegram' },
  { value: 'webhook', label: 'Webhook' },
];
const SEVERITIES = [
  { value: 'danger', label: 'Danger only' },
  { value: 'warning', label: 'Warnings and above' },
  { value: 'info', label: 'Everything' },
];
const MAX_HEADERS = 5;

interface Header {
  name: string;
  value: string;
}

/** True for http to anything but this machine or a private IPv4 address. */
function sendsInClear(url: string): boolean {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return false;
  }
  if (parsed.protocol !== 'http:') return false;
  return !/^(localhost|\[::1\]|127\.[\d.]+|10\.[\d.]+|192\.168\.[\d.]+|172\.(1[6-9]|2\d|3[01])\.[\d.]+)$/.test(parsed.hostname);
}

const configured = (info: SecretInfo) => `configured${info.hint ? ` · ${info.hint}` : ''}`;

function generateSecret(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes)).replaceAll('+', '-').replaceAll('/', '_').replaceAll('=', '');
}

/** A stored secret shows as "configured" until the user asks to replace it; `value` undefined means keep. */
function SecretField({ label, id, stored, value, onChange, visible = false, onRemove, hint, error }: {
  label: string;
  id: string;
  stored: SecretInfo | undefined;
  value: string | undefined;
  onChange(value: string | undefined): void;
  visible?: boolean;
  onRemove?(): void;
  hint?: string;
  error?: string;
}) {
  if (stored?.configured && value === undefined)
    return (
      <div className={styles.stored}>
        <span className={styles.storedLabel}>{label}</span>
        <span className={styles.meta}>{configured(stored)}</span>
        <Button variant="ghost" size="xs" aria-label={`Replace ${label}`} onClick={() => onChange('')}>
          Replace
        </Button>
        {onRemove && (
          <Button variant="ghost" size="xs" aria-label={`Remove ${label}`} onClick={onRemove}>
            Remove
          </Button>
        )}
        {error && <p className={styles.storedError}>{error}</p>}
      </div>
    );
  return (
    <Field label={label} id={id} mono hint={hint} error={error}>
      {({ readOnly: _, ...c }) => (
        <input {...c} type={visible ? 'text' : 'password'} value={value ?? ''} autoComplete="new-password" spellCheck={false} onChange={(e) => onChange(e.target.value)} />
      )}
    </Field>
  );
}

export function ChannelDialog({ channel, onSaved, onClose }: { channel?: NotifyChannel; onSaved(): void; onClose(): void }) {
  const uid = useId();
  const [name, setName] = useState(channel?.name ?? '');
  const [type, setType] = useState<ChannelType>(channel?.type ?? 'telegram');
  const [minSeverity, setMinSeverity] = useState<MinSeverity>(channel?.minSeverity ?? 'warning');
  const [chatId, setChatId] = useState(channel?.config.chatId ?? '');
  const [botToken, setBotToken] = useState<string>();
  const [url, setUrl] = useState<string>();
  const [signing, setSigning] = useState<string>();
  const [generated, setGenerated] = useState(false);
  // "Replace" with nothing typed keeps the stored secret; only "Remove" clears it.
  const [removeSigning, setRemoveSigning] = useState(false);
  const [headers, setHeaders] = useState<Header[]>((channel?.config.headers ?? []).map((n) => ({ name: n, value: '' })));
  const [chats, setChats] = useState<TelegramChat[]>();
  const [chatError, setChatError] = useState<string>();
  const [busy, setBusy] = useState<'save' | 'test' | 'chats'>();
  const [error, setError] = useState<string>();
  // What the server refused, by its field name; a mark goes when that field is edited.
  const [refused, setRefused] = useState<Record<string, string>>({});
  const accept = (field: string) => setRefused(({ [field]: _edited, ...rest }) => rest);
  const [tested, setTested] = useState<{ ok: boolean; text: string }>();
  const stored = channel?.secrets;

  function config(): ChannelRequest['config'] {
    return type === 'telegram' ? { chatId: chatId.trim() } : { headers: headers.map((h) => h.name.trim()).filter(Boolean) };
  }

  /** Only what the user typed: an omitted secret keeps the stored value. */
  function secrets(): ChannelSecrets {
    if (type === 'telegram') return botToken ? { botToken: botToken.trim() } : {};
    const out: ChannelSecrets = {};
    if (url) out.url = url.trim();
    if (signing !== undefined && (signing !== '' || removeSigning)) out.signingSecret = signing;
    const values = headers.filter((h) => h.name.trim() !== '' && h.value !== '').map((h) => [h.name.trim(), h.value]);
    if (values.length > 0) out.headers = Object.fromEntries(values);
    return out;
  }
  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy) return;
    setBusy('save');
    setError(undefined);
    setTested(undefined);
    setRefused({});
    const body: ChannelRequest = { name: name.trim(), type, enabled: channel?.enabled ?? true, minSeverity, config: config(), secrets: secrets() };
    try {
      if (channel) await api.updateChannel(channel.id, body);
      else await api.createChannel(body);
      onSaved();
    } catch (e) {
      setError(messageOf(e));
      setRefused(fieldErrorsOf(e));
      setBusy(undefined);
    }
  }

  async function test() {
    setBusy('test');
    setError(undefined);
    setTested(undefined);
    setRefused({});
    try {
      await api.test({ channelId: channel?.id, name: name.trim(), type, config: config(), secrets: secrets() });
      setTested({ ok: true, text: 'Test sent' });
    } catch (e) {
      setTested({ ok: false, text: messageOf(e) });
      setRefused(fieldErrorsOf(e));
    } finally {
      setBusy(undefined);
    }
  }

  async function findChats() {
    setBusy('chats');
    setChatError(undefined);
    setChats(undefined);
    try {
      setChats(await api.telegramChats(botToken ? { botToken: botToken.trim() } : { channelId: channel?.id }));
    } catch (e) {
      setChatError(messageOf(e));
    } finally {
      setBusy(undefined);
    }
  }

  const hasToken = !!botToken || !!stored?.botToken?.configured;

  return (
    <Dialog open title={channel ? 'Edit channel' : 'Add channel'} onClose={onClose}>
      <form className={styles.form} onSubmit={(e) => void submit(e)}>
        {channel ? (
          <p className={styles.meta}>{TYPES.find((t) => t.value === type)?.label}</p>
        ) : (
          <Segmented label="Channel type" options={TYPES} value={type} onChange={(v) => setType(v as ChannelType)} />
        )}
        <Field label="Name" id={`${uid}-name`} mono>
          {(c) => <input {...c} value={name} maxLength={40} onChange={(e) => setName(e.target.value)} />}
        </Field>
        <Field label="Send" id={`${uid}-severity`}>
          {({ readOnly: _, ...c }) => (
            <select {...c} value={minSeverity} onChange={(e) => setMinSeverity(e.target.value as MinSeverity)}>
              {SEVERITIES.map((s) => (
                <option key={s.value} value={s.value}>
                  {s.label}
                </option>
              ))}
            </select>
          )}
        </Field>
        {type === 'telegram' ? (
          <>
            <p className={styles.hint}>Create a bot with @BotFather, send it a message, then press Find chat.</p>
            <SecretField label="Bot token" id={`${uid}-token`} stored={stored?.botToken} value={botToken} onChange={setBotToken} />
            <Field label="Chat id" id={`${uid}-chat`} mono hint="A numeric id or @channelname.">
              {(c) => <input {...c} value={chatId} onChange={(e) => setChatId(e.target.value)} />}
            </Field>
            <div>
              <Button variant="secondary" size="sm" loading={busy === 'chats'} disabledReason={hasToken ? undefined : 'Enter the bot token first'} onClick={() => void findChats()}>
                Find chat
              </Button>
            </div>
            {chatError && (
              <Banner kind="danger" title="Could not list chats">
                {chatError}
              </Banner>
            )}
            {chats?.length === 0 && <p role="status">Send any message to the bot (or add it to the group), then try again.</p>}
            {!!chats?.length && (
              <fieldset className={styles.chats}>
                <legend>Chats</legend>
                {chats.map((chat) => (
                  <label key={chat.id}>
                    <input type="radio" name={`${uid}-chats`} checked={chatId === String(chat.id)} onChange={() => setChatId(String(chat.id))} />
                    <span>
                      {chat.title}
                      <span className={styles.chatMeta}>{`${chat.type} · ${chat.id}`}</span>
                    </span>
                  </label>
                ))}
              </fieldset>
            )}
          </>
        ) : (
          <>
            <SecretField label="URL" id={`${uid}-url`} stored={stored?.url} value={url} onChange={setUrl} />
            {url && sendsInClear(url) && (
              <Banner kind="warning" title="Sent over plain http">
                The request is not encrypted, so anyone on the way can read it.
              </Banner>
            )}
            <SecretField
              label="Signing secret"
              id={`${uid}-signing`}
              hint="Optional. Signs each request so the receiver can check it."
              stored={removeSigning ? undefined : stored?.signingSecret}
              value={signing}
              visible={generated}
              error={refused['secrets.signingSecret']}
              onChange={(v) => {
                setSigning(v);
                setGenerated(false);
                accept('secrets.signingSecret');
              }}
              onRemove={() => {
                setRemoveSigning(true);
                setSigning('');
                accept('secrets.signingSecret');
              }}
            />
            <div className={styles.cluster}>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => {
                  setSigning(generateSecret());
                  setGenerated(true);
                  accept('secrets.signingSecret');
                }}
              >
                Generate
              </Button>
              {generated && signing && <CopyButton text={signing} />}
            </div>
            <ListEditor
              title="Headers"
              addLabel="Add header"
              items={headers}
              onChange={(next) => next.length <= MAX_HEADERS && setHeaders(next)}
              newItem={() => ({ name: '', value: '' })}
              errors={Object.fromEntries(headers.flatMap((h, i) => (refused[HEADER_FIELD + h.name.trim()] ? [[i, refused[HEADER_FIELD + h.name.trim()]]] : [])))}
              row={(header, i, update, errorId) => {
                const info = stored?.headers?.[header.name];
                return (
                  <>
                    <input className={styles.headerInput} aria-label={`Header ${i + 1} name`} value={header.name} placeholder="name" spellCheck={false} onChange={(e) => update({ ...header, name: e.target.value })} />
                    <input
                      className={styles.headerInput}
                      aria-label={`Header ${i + 1} value`}
                      type="password"
                      autoComplete="new-password"
                      value={header.value}
                      placeholder={info?.configured ? configured(info) : 'value'}
                      aria-invalid={errorId ? 'true' : undefined}
                      aria-describedby={errorId}
                      onChange={(e) => {
                        update({ ...header, value: e.target.value });
                        accept(HEADER_FIELD + header.name.trim());
                      }}
                    />
                  </>
                );
              }}
            />
          </>
        )}
        {error && (
          <Banner kind="danger" title="Could not save">
            {error}
          </Banner>
        )}
        {tested && (
          <Banner key={tested.text} kind={tested.ok ? 'info' : 'danger'} title={tested.ok ? tested.text : 'Test failed'}>
            {tested.ok ? undefined : tested.text}
          </Banner>
        )}
        <div className={styles.actions}>
          <Button variant="secondary" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="secondary" loading={busy === 'test'} onClick={() => void test()}>
            Send test
          </Button>
          <Button variant="primary" type="submit" loading={busy === 'save'} disabledReason={name.trim() === '' ? 'Enter a name' : undefined}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
