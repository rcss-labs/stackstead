# Security

Back to the [README](../README.md).

## The short version

Whoever can use Stackstead can control Docker on that machine, and Docker
access is equivalent to root. Treat the Stackstead login like a root password.

- Stackstead listens on `127.0.0.1` only by default.
- Stackstead writes a service's Dockerfile only inside that stack's own
  folder, after resolving symlinks at write time, and never through a
  symlinked file. Dockerfiles outside the folder are view-only, and reading
  them is limited to the allowed directories (regular files up to 1 MiB). A
  Dockerfile runs commands at build time, just as a compose file does, so the
  trust model is unchanged: the same root-equivalent access Stackstead already
  has.
- There is one admin account. Passwords are hashed with argon2id, sessions use
  an HTTP-only, SameSite=Strict cookie (`__Host-` prefixed and Secure over HTTPS; see [Give Stackstead its own hostname](#give-stackstead-its-own-hostname-and-use-https)), and login is rate-limited per client address (see [Remote access](#remote-access) for proxies).
- **CSRF.** One middleware guards every unsafe (POST, PUT, PATCH, DELETE)
  `/api/` request, in addition to `SameSite=Strict`, which does not stop other
  pages on the same site (another app on the same host, a sibling subdomain).
  The request is refused with 403 `bad_origin` when the browser says it is
  `cross-site` or `same-site` (`Sec-Fetch-Site`), or, when that header is
  absent, when the `Origin` host[:port] differs from `Host`. Requests with
  neither header (the CLI, scripts) and server-to-server peer requests, which
  use the peer credential instead of the cookie, are not browser traffic and
  pass. Behind a reverse proxy a modern browser sends `Sec-Fetch-Site:
  same-origin`, which passes whatever `Host` the proxy forwards. Limitation:
  an older browser without `Sec-Fetch-Site` falls back to the Origin check, so
  the proxy must forward the original `Host` (see [Remote access](#remote-access));
  otherwise its unsafe requests are refused.
- Open event, log and terminal streams end when their session does: at once
  for logout, a password change (other sessions) or a reset, when the session
  expires, and within 30 seconds for a reset run from the host command line
  (a separate process). Removing a
  connected server ends the streams to and from it.
- The web UI is served with a strict Content-Security-Policy, `nosniff` on
  every response, and never renders log, compose or error text as HTML. The
  policy allows scripts from the same origin only: the theme script
  (`/theme.js`, which sets the theme before first paint) is a same-origin
  classic script, so no inline script and no third-party origin is needed.
  The browser's `localStorage` holds only the theme and density preferences.
- `GET /api/host`, for signed-in users only, discloses the hostname, CPU core
  count and memory totals, free and total space of the stacks directory's
  filesystem and the name of one network interface. Nothing else from Docker's
  `/info` is exposed: no IP addresses, kernel version, mounts or environment.
- Any signed-in user can read the logs of every container on the host and
  start, stop or restart containers that are not in a registered stack. The
  server refuses those actions on registered stacks' containers, whatever the
  client sends. Container details never include environment variables or the
  command line.
- Macvlan/ipvlan networks put containers directly on the LAN, bypassing
  Docker's port publishing, so host firewall rules do not apply to them.
  `parent` goes to Docker as a driver option only; the interface list reads
  `/proc/net/route` only for routing information.
- The optional Prometheus endpoint has its own bearer token. It is shown once,
  and only its SHA-256 is stored.
- Update check: once a day (once an hour after a failure, and when you press
  Check now in Settings) the server makes one HTTPS request to
  `https://github.com/rcss-labs/stackstead/releases/latest/download/SHA256SUMS`
  to show "update available". It sends only `User-Agent: stackstead/<version>`
  and your IP address as any request does. Redirects are followed only to
  GitHub's own hosts. Set `update_check: false` (or `STACKSTEAD_UPDATE_CHECK=0`)
  on air-gapped hosts; Settings then shows "checks off". Nothing is ever
  downloaded or installed by the server or the browser. This setting does not
  cover the image update checks, which contact the registries of your images
  every 6 hours by default: turn those off on the Updates screen (see
  [Image updates](#image-updates)).
- `stackstead upgrade` runs only from a terminal. It verifies the downloaded
  asset against the release's `SHA256SUMS` before using it, with the same
  limit as the install script: the sums come from the same release page, so
  this catches corruption and wrong files, not a compromised publisher
  (releases are not signed yet). As root it runs the installer by absolute
  path with a fixed `PATH`, never through a shell command line, from a fresh temporary
  directory it removes afterwards. `--base-url` replaces the source (HTTPS or
  loopback HTTP only) and prints a warning.

## Remote access

For access from other machines, put a TLS reverse proxy in front and make it
forward the original Host and client address, for example with nginx:

```nginx
proxy_http_version 1.1;
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection $connection_upgrade;   # map $http_upgrade $connection_upgrade { default upgrade; '' close; }
proxy_set_header Host $http_host;
proxy_set_header X-Forwarded-For $remote_addr;
proxy_set_header X-Forwarded-Proto $scheme;
```

Login and password-change attempts are rate-limited per client address (five
failures per 15 minutes). By default that address is the TCP peer, so every
user behind one proxy shares a single limit and one person's failures can lock
the others out. List the proxy in `trusted_proxies` (IP addresses or CIDR
ranges; env `STACKSTEAD_TRUSTED_PROXIES`, comma-separated), for example
`trusted_proxies: [127.0.0.1, "::1"]`. Stackstead then reads `X-Forwarded-For`
only from connections that come from a listed proxy, uses the rightmost entry
that is not itself a listed proxy, and falls back to the proxy's own address if
the header is malformed. From any other peer the header is ignored, since a
client can forge it. Make the proxy overwrite the header (`$remote_addr` above
does; `$proxy_add_x_forwarded_for` appends to a client-supplied one, which
Stackstead also handles).

### Give Stackstead its own hostname, and use HTTPS

Browsers do not isolate cookies by port (RFC 6265 section 8.5). A session
cookie set by `http://nas.lan:8420` is also sent to `http://nas.lan:8080`, so
every other web app on the same hostname receives the admin's session token,
which is root-equivalent, and over plain HTTP it travels in clear text.
Stackstead exists to run other web apps on the same host, so:

- Serve Stackstead on a dedicated hostname (for example `stackstead.example.com`)
  that no workload shares, and publish workloads under other hostnames.
- Serve it over HTTPS. Over TLS, either directly or through a proxy that sends
  `X-Forwarded-Proto: https`, the session cookie is
  named `__Host-stackstead_session` and is `Secure`, `HttpOnly`, `SameSite=Strict`,
  `Path=/` with no `Domain`. Browsers then refuse to let a sibling service
  overwrite it and never send it over plain HTTP.
  Make the proxy set the header (as in the snippet above). A client that forges
  it only gets a Secure cookie its own browser will not send over plain HTTP.
- Over plain HTTP the cookie keeps the name `stackstead_session` and is not
  `Secure`, because browsers reject the `__Host-` prefix without `Secure`. The
  server accepts either name. Logout clears both.

Sessions have a fixed 7-day lifetime; there is no idle timeout.

Each open browser tab keeps an `/api/events` stream plus the active tab's own
stream (logs, metrics or an operation). HTTP/1.1 allows only 6 connections per
origin, so behind an HTTP/1.1 proxy more than about two tabs can starve regular
requests. Use an HTTP/2 reverse proxy, or keep at most two tabs open.

## Connected servers

Two Stackstead servers can be connected, so each web UI can show and manage
both. On one server, Settings → Connected servers creates a connection token.
Pasting it into the other server's Add server form pairs them.

**A connection is root on both machines.** Anyone signed in to one server can
do on the other whatever that server's admin can. Connect only servers you
would give a root password to.

- Connection tokens start with `ssc_`. A token is shown once, works once and
  expires after 15 minutes. At most five are outstanding; a sixth invalidates
  the oldest. Only its SHA-256 is stored.
- Each direction has its own peer credential, starting with `ssp_`. The server
  that issued a credential keeps only its SHA-256. The server that holds it
  keeps the plaintext in SQLite, in the 0700 state directory. `stackstead db
  backup` includes it, so a backup is as sensitive as the database. No API
  returns a credential after it is created, and none is logged.
- Peers send the credential in an `X-Stackstead-Peer` header, never in
  `Authorization`. A proxy's own login can stay in place; see
  [install.md](install.md#connected-servers-behind-a-login-proxy).
- HTTPS is required. Plain `http://` is allowed only when every resolved
  address of both servers is private (loopback, RFC 1918, `fc00::/7`, or
  link-local) and you tick "I accept sending a root-equivalent credential
  unencrypted". Self-signed certificates work with a CA certificate or a
  pinned SHA-256 fingerprint. A pin is used only when the certificate is not
  publicly trusted. When you add a server, this server tells the other one how
  to verify it: the CA certificate you gave for this server's address, or else
  the fingerprint of the certificate this server presents at its own advertised
  address (found by probing it) unless that certificate is publicly trusted.
- Peer credentials cannot reach `/api/peers`, `/api/settings`, `/api/password`,
  `/api/logout`, `/api/setup`, `/api/servers`, `/api/fleet`, `/api/notifications`
  or the notification rules of a stack or service. Those answer
  403 `peer_forbidden`. This stops a connected server from chaining further
  or changing this server's settings by accident. **It is not a security
  boundary.** A peer can read this server's database through the file browser
  or compose, and from there reach anything else this server holds. Do not
  rely on it to keep connected servers apart.
- Removing a connection takes effect at once on the server where you remove
  it. The other side is told immediately if it can be reached, otherwise at
  its next status check.
- A backup restored onto a different machine keeps the original instance ID,
  so the copy looks like the original server. Remove the connection on both
  sides and pair again.

## First-run setup

The first visit creates the admin account. It always needs the one-time setup
token that Stackstead prints in its log (`journalctl -u stackstead` under
systemd), also from the machine itself. A request from loopback is not proof of
a local user: a reverse proxy on the same host connects from loopback too, and
one left on its defaults (nginx sends the upstream address as `Host` and adds
no forwarding header) looks exactly like a local browser. With shell access to
the host you can skip the token: `stackstead admin set-password` creates the
admin directly. The same setup works from a shell:

```bash
curl -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<12+ chars>","setupToken":"<token>"}' \
  http://127.0.0.1:8420/api/setup
```

## Password change

`POST /api/password` keeps the session you are using and drops every other
session at once, so a stolen cookie dies with the change. A wrong current
password answers 403 (not 401, which the UI treats as "session gone") and
counts against the same per-IP limiter as logins (429 when exceeded). The UI
never echoes either password.

## Container exec

`GET /api/containers/{id}/exec` opens a shell or command inside any running
container, from the web terminal and `stackstead exec`. Whoever is signed in
can use it, and so can a connected server using its credential; there are no
per-user permissions. A shell in a container is as powerful as Docker access,
so treat it like the rest of the signed-in surface.

- **Origin check.** The Origin header's host[:port] must equal the request's
  `Host` (case-insensitive), otherwise the server answers 403 `bad_origin`.
  The scheme is not compared, because not every proxy setup does
  forward `X-Forwarded-Proto`. This blocks cross-site WebSocket hijacking with
  the admin's cookie. A missing Origin is allowed: browsers always send one,
  and any other client still needs a valid credential.
- **Reverse proxy.** The Origin check compares against the `Host` the server
  receives, so the proxy must forward it with its port when not on 80/443
  (nginx: `proxy_set_header Host $http_host;`, not `$host`). It must also pass the WebSocket upgrade (HTTP/1.1 with `Upgrade` and `Connection` headers, as in the snippet above); without that every terminal fails with 400 "websocket upgrade required". An Origin equal to
  Host cannot stop DNS rebinding; the `SameSite=Strict` session cookie is the
  defence there.
- **Audit.** Every session writes a `container.exec` start entry and an end
  entry to the action log: who (the user, or the peer actor for a forwarded
  session), the container, the stack or `host`, the command line (`auto shell`
  for the default) and the user. End results are `exit <code>`,
  `disconnected`, `detached`, `idle`, `session_expired`, `shutdown` or
  `error`. Keystrokes and output are never recorded, but the command line, including its arguments, is stored: do not pass secrets as arguments. Refused attempts
  (403, 409, 429) are not logged.
- **Turning it off.** Set `exec_enabled: false`; the route then answers 403
  `exec_disabled`. `exec_max_sessions` (default 8) caps concurrent sessions.
- **Idle timeout.** `exec_idle_timeout` (default 30m, `0s` disables) closes a
  session with no data in either direction, after a warning. Ping and resize
  do not count as activity. The session is also re-checked every 20 s and ends
  when the login is gone (logout, expiry, password change); for a session forwarded from another server, the remote re-checks the peer credential, not the browser's login.
- **Best effort on disconnect.** Closing the connection sends EOF to stdin and
  SIGHUP for a TTY, which ends interactive shells. Docker has no "kill exec",
  and Stackstead cannot do more: the service runs unprivileged, and on macOS
  the processes live inside the Docker VM. A non-TTY (`-T`) command that
  ignores stdin EOF keeps running until it exits on its own; the audit end
  entry records `detached` when the process is still running after the
  disconnect.

## Image library

Images are built from files uploaded through the signed-in UI or API, and any
signed-in user can create, build and delete them: a Dockerfile runs commands
at build time, so this is the same root-equivalent access Stackstead already
has. Upload contents are stored on disk under `DataDir/images` (directories
0700, files 0600), so they are only as private as the data directory; do not
upload secrets in a build context. Uploads are capped by `image_max_file_bytes`
and `image_max_context_bytes`, paths that escape the context (`..`, absolute,
backslash, NUL) are refused, and builds are bounded by
`image_operation_timeout`. Build logs are capped at 8 MiB and are text only.
Registry credentials (Docker Hub tokens, AWS keys and session tokens) are
stored at rest in the SQLite database under the data directory, which is 0700.
They are write-only through the API (a view carries a single `configured` flag,
plus the non-secret ECR access key id), are never forwarded to peers, and are
redacted from logs, action history, error messages and push output. `stackstead db backup` includes
the registry credentials, so a backup is as sensitive as the database (backup
archives do not: see [Backups and restore](#backups-and-restore)). The
`/api/settings/registries` routes are on the peer denylist. The GitHub token
(for images built from a repository) is stored the same way: in SQLite under
the 0700 data directory, write-only (`GET /api/settings/github` answers only
`{configured, login}`), never forwarded to peers, redacted from logs, action
history and errors, and included in `stackstead db backup` (not in backup archives). It is sent only to
the GitHub API; the tarball download follows one redirect to the archive host
and the token is dropped on a redirect to another host, so it is never sent
to the archive host. `/api/settings/github` is on the peer
denylist. Other image data is the uploaded build context, its
revisions, build args (not for secrets; they are saved in plain text and can
appear in build output) and build logs.

A connected server's peer credential can reach `/api/images/...`: `/api/images`
is not among the denied prefixes listed under
[Connected servers](#connected-servers), so a peer can create, upload to, build
and delete images here through forwarding, exactly as it can manage stacks.
That matches stacks and is not a security boundary; see the caveat there.
See [Image library](api.md#image-library).

### Sharing images with connected servers

The peer image surface is read-only: `GET /api/peer/images`, `GET
/api/peer/images/usage` and `GET /api/peer/images/{slug}/versions/{tag}/tar`.
They accept only the peer credential (a session cookie does not reach them),
answer 401 `peer_not_paired` otherwise, and expose no build logs, build
output, push targets or registry credentials; failed versions are not served.
The `/api/peer/images` routes serve this server's own images only, so a peer
cannot read another server's library through them. The operator routes
differ: forwarded to `/api/images`, a peer credential is treated as an
operator and gets the merged library, including the images of this server's
own paired servers, and can fetch them here. Pairing is not transitive for
the peer routes, but it is for what a paired server can reach through
forwarding.

What a peer credential can do with images: read the owner's library and
usage, download any succeeded version's archive (so a paired server can read
every image's contents, including files baked into it), and, through
forwarding to `/api/images/...`, create, build, push and delete images as an
operator would (see above). It cannot read registry or GitHub settings
(`/api/settings/...` stays denied) and cannot write anything through the peer
image routes.

A fetched archive cannot create other tags. The archive is inspected as it
streams into the local engine and is refused if its `manifest.json`,
`repositories` or `index.json` names any tag other than the requested
reference, if metadata files are hidden (not at the archive root, symlinks,
oversized) or the tar is malformed, so a compromised peer cannot plant
`nginx:latest` or another tag on this server. The loaded image's ID must also
match the one the owner recorded. A nested OCI index blob that names another
tag is not parsed. This was verified on Docker 29.3.1 with the containerd image
store, where a nested index does not create tags; re-verify it when Docker is
upgraded. The check (`TestIntegrationLoadNeverCreatesForeignTags`) needs a
Docker socket and runs only with `-tags integration`. The classic image store's
loader reads only `manifest.json` and `repositories`, and both are checked, so
nothing else can name a tag there. A stalled transfer is cut after 60 seconds.

Image retention only ever removes versions from this server's local Docker and
database. It never deletes anything in a registry, and it holds no registry
credentials of its own, so a pushed version outlives its local copy.

## Image updates

Checking for updates makes outbound HTTPS requests to the registries of the
images your stacks use: manifests, image configs and tag lists. With the check
interval set to 0 and no **Check now**, Stackstead sends none. It reads the
service user's Docker logins and credential helpers, `certs.d` and the daemon's
insecure registries, and never stores or logs credentials. Image labels and tag
names come from the publisher and are shown as untrusted text; only `http` and
`https` links are offered.

An update pulls and runs whatever the registry now serves under that tag, with
the access the stack already has. A healthcheck only shows that the service
starts, not that the image is trustworthy.

## Storage cleanup

Signed-in users can delete unused images, volumes and build cache. Deleting a
volume permanently destroys its data. Typed confirmation prevents mistakes;
it does not restrict a signed-in user, whose Docker access is root-equivalent.
Every cleanup requires an authenticated JSON plan and confirmation. The server
rechecks ownership, use and identity before removing each exact item without
force. Stack-declared and registered-project-labelled volumes stay protected
when stopped; images used by any container and volumes in use are refused.
Unknown stack declarations block otherwise unprotected volume cleanup, and a
volume without a creation timestamp is refused. The build-cache fallback is
explicitly **not exact**, because Docker can prune all currently unused cache.

The persistent action log records who deleted or skipped which item, the time,
result and estimated bytes (actual aggregate bytes for fallback cache pruning).
Compose interpolation output is never stored, returned or logged; image env,
command and entrypoint and volume driver options are omitted. Names, labels,
tags and Docker messages are rendered as text. See [Storage](api.md#storage).

## Notifications

Telegram bot tokens, webhook URLs, signing secrets and header values are
stored in plain text in the database, which only the service user can read.
The API never returns them (only `configured` and the last four characters),
and they are removed from errors and logs. `stackstead db backup` copies do
include them. [Backup archives](#backups-and-restore) do not: a restored host
gets its channels without secrets and disabled, so it stays silent until you
enter them again.

Messages carry stack and service names, states, exit codes and the first line
of a failed operation's error. Telegram is a third party that receives them.

A signed-in user can make the server send requests to any URL, including
addresses on your network and on loopback; this is intended, and signed-in
users are already root-equivalent. A saved webhook's signing secret and
header values stay with its server: when the scheme, host or port of the URL
changes, for a save or a test, they must be entered again. Connected servers are refused the
notification routes, which like the other refusals is a guard against accidents and not a
security boundary: the tokens are stored in this server's database in plain text.

## Backups and restore

Backups are archives of the database, the files of every stack, optionally
their volumes and images, and the host's identity. They are as sensitive as the
host itself. See [Backups](cli.md#backups) and [`/api/backups`](api.md) for the
commands and [routes](api.md#backups).

### What an archive contains

Volume data means named volumes and directory bind mounts. A bind of a single
file (such as `./nginx.conf`) inside the stack directory is kept with the
stack's files; one outside it (such as `/etc/localtime`) is not backed up, and
the run lists it as skipped. A build-only service whose image no container
shows is also listed as skipped.

**Archives can be encrypted, and should be.** An archive holds the `.env` files
and compose files of every stack and the database: password hashes and session
tokens, and the peers' and registries' non-secret settings. Anyone who can read an
unencrypted archive can sign in as the admin. Turn on **Encrypt archives** in
the backup settings (or keep archives where only the Stackstead operator can
read them). The settings screen warns while it is off.

- **Credentials are never archived**, encrypted or not: the S3 secret key, the
  GitHub token, the paired servers' outgoing credentials, the registry
  secrets and the notification channel secrets are removed from the archived
  database, and the channels are archived disabled. A clone restored from an
  archive therefore cannot write to the original's bucket, call its peers or
  push to its registries, even if the passphrase leaks. After a restore you
  enter the S3 secret, the GitHub token, the registry and notification channel
  credentials again, re-enable the channels and pair the peers again. (`stackstead db backup` still copies the whole database,
  credentials included.)
- **Format.** The archive stream is `gzip(tar)` sealed in 64 KiB chunks with
  ChaCha20-Poly1305. The key comes from your passphrase with Argon2id (64 MiB,
  3 passes) and HKDF-SHA256. A header (magic, Argon2 parameters, salts, key id)
  is authenticated with every chunk; each chunk's nonce is a counter plus a
  final-chunk flag. A flipped byte anywhere, a truncated, reordered, duplicated
  or extended archive all fail authentication (`archive_tampered`, exit 6). A
  wrong passphrase is told apart before any data is read (`wrong_passphrase`).
  Encrypted archives end in `.tar.gz.enc`.
- **Where the passphrase lives.** Scheduled runs need it unattended, so it is
  stored in `<data_dir>/backup.key` (mode 0600, never archived, never returned
  by the API; the API shows only whether one is set and its short key id). It
  protects archives that leave the host, such as an S3 bucket or an offsite copy
  and a leaked read-only key. It does not protect against anyone who can read the data
  directory, such as an operator with service-user access; they can read it like
  the database (a paired peer has comparable reach, see
  [Connected servers](#connected-servers)). Back it up apart
  from the archives (see [Installing](install.md#where-things-go)). **If you lose the
  passphrase the archives cannot be recovered.** If the key file is missing while
  encryption is on, a run fails instead of writing a plaintext archive.
- **Changing the passphrase** affects later archives only. Each archive's sidecar
  and manifest carry the key id of the passphrase it needs, shown in the
  archive list and the restore preview. Old archives are not re-encrypted.
- **What stays visible.** The manifest sidecar next to an archive is plaintext, so
  listing and previews work without the passphrase: it shows the host name, stack
  names, compose paths, bind sources and image names to anyone who can read the
  bucket. It carries an HMAC under a key derived from the passphrase, and a
  restore uses it only after the HMAC checks and it matches the manifest inside
  the encrypted archive.
- **Restores.** An unencrypted archive cannot be authenticated, so a restore
  refuses it unless you acknowledge it (the "I trust the source of this archive"
  box, `allowUnencrypted` in the API, `--allow-unencrypted` on the CLI): a
  changed archive can run anything as root on the host. Before anything on the
  host changes, the restore reads and verifies the whole archive, so the archive
  is read twice and an S3 archive is downloaded twice. The passphrase for a
  restore comes from the request, the CLI's `--passphrase-file`, the
  `STACKSTEAD_BACKUP_PASSPHRASE` environment variable, the key file in the data
  directory, or a terminal prompt, in that order.
- This is symmetric: anyone holding the passphrase, such as a compromised host,
  can forge an archive. There is no separate signing key.

- The local folder is created `0700` and its files `0600`. A folder you point
  at an existing, wider-open directory is your responsibility.
- For S3, turn on server-side encryption (SSE-S3 or SSE-KMS) and add a bucket
  policy that denies access to everyone but the backup identity and denies
  non-TLS requests. Block public access on the bucket.
- Give the backup identity the least access that works:

  ```json
  {
    "Version": "2012-10-17",
    "Statement": [
      {"Effect": "Allow", "Action": ["s3:PutObject", "s3:GetObject", "s3:AbortMultipartUpload"],
       "Resource": "arn:aws:s3:::BUCKET/PREFIX/*"},
      {"Effect": "Allow", "Action": "s3:DeleteObject",
       "Resource": "arn:aws:s3:::BUCKET/PREFIX/.stackstead-test-*"},
      {"Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::BUCKET",
       "Condition": {"StringLike": {"s3:prefix": ["PREFIX/*"]}}}
    ]
  }
  ```

  With no prefix, use `arn:aws:s3:::BUCKET/*` and
  `arn:aws:s3:::BUCKET/.stackstead-test-*` for the object resources, and omit the
  `s3:prefix` condition on `s3:ListBucket`.

  `DeleteObject` is needed only to remove the small object the connection test
  writes (`<prefix>/.stackstead-test-<random>`).
- **Stackstead never deletes archives in S3.** Retention there is yours to set
  with a bucket lifecycle rule (expire objects under the prefix after N days).
  Only the local folder is pruned, by its keep-last setting.

### Restore safety

- Archive entries are confined. A link in a stack's files cannot point outside
  that stack's directory, and volume data is written only through Docker, inside
  a helper container, never by Stackstead directly on the host.
- Bind mounts are restored only under `allowed_roots`. A bind outside them, or
  one that covers an allowed root, a stack directory or the data directory, is
  skipped and reported, never emptied. That confines what the *restore itself*
  writes. It does not limit what a restored compose file can do once started:
  the file can itself be `privileged`, add capabilities, pass devices, join the
  host's namespaces or mount `/:/host`, and Docker runs it as root. Stackstead
  only warns about this; it does not refuse such files.
- **An archive from another host is not started by default.** An archive whose
  instance id is not this host's (every restore onto a fresh host, a backup
  planted or swapped in storage, a stack taken from a colleague's server) is
  *foreign*. Whole-host and single-stack restores leave its stacks stopped unless
  you ask to start them (the "Start" tick box, `start` and `startStacks` in the
  API, `--start` on the CLI), so the restored files can be read first. A
  restore of the same instance's archive starts what was running, as before.
  This includes a project whose running containers the restore had to stop
  because their volumes are replaced: for a foreign archive it stays stopped
  (the report says `left stopped: archive comes from another host`) instead
  of coming back on the restored compose file. For your own archive such a
  project is still brought back after the restart even without a request to
  start stacks. If a restore fails, the original containers are restarted
  unchanged.
- **A risk summary lists the host-reaching settings before you confirm.** Every
  restore preview, the CLI summary and the setup screen list, per stack, each
  `privileged` service, added capability (`cap_add`), device, bind mount of a
  host path (absolute, `~` or `..`, or a `${VARIABLE}` that could expand to
  one), `pid`/`ipc`/`network_mode`/`userns_mode`/`cgroup: host`, disabled
  security profile (`unconfined`, `label:disable`) and volume `device:` path found
  in the stack's compose files (`compose*.y*ml`, `docker-compose*.y*ml` and other
  YAML files at the top of the stack directory), or a file that cannot be
  parsed. The scan reads the files as plain YAML: nothing is interpolated or
  executed, files over 4 MiB are not parsed, and anything the compose file
  inherits from `.env`, includes (`include:`, `extends`) or another file is not
  followed. A clean summary is not a safety guarantee.
- Restoring a single stack first copies that stack's files (compose files,
  `.env` and the rest of its directory, not bind data) to
  `<data_dir>/backups/pre-restore/<stack>-<UTC timestamp>/`. A whole-host
  restore keeps only the previous database, as `stackstead.db.bak-<UTC timestamp>`
  next to the new one. In both cases bind and volume contents are replaced and
  not kept; take a backup first if you may want them.

### Whole-host restore

`stackstead restore <source>` runs on the host with the server stopped and is
authorized by shell access to the host, with the same trust as first-run setup.
In the UI, the same restore on a fresh install is authorized by the setup token.
Whoever holds it can name **any file the server can read, or any S3 endpoint**,
as the source. That is by design; guard the setup token like a root password and
do not leave a fresh install exposed.

- **A restored host keeps the original's identity**, including the identity
  paired servers know it by. Do not run the original and the restored host at the
  same time; paired servers and tokens cannot tell them apart.
- **A restore signs everyone out.** A backup holds the sessions and connection
  tokens of the moment it was taken, so a session revoked since (after a stolen
  cookie, say) would work again. Both `restore` and `db restore` delete every
  session, connection token and pairing in progress before the server serves;
  paired servers keep their credentials. Sign in again afterwards.
- **The backup schedule comes back paused.** A restored host must not start
  writing to the original's destinations unnoticed. The pause is stored in the
  restored database and retried at every start until it is confirmed; the UI
  shows a banner until you save the schedule enabled again.
- Uploading an archive on the setup screen sends the whole file in one request
  to `/api/setup/restore/upload`. Raise the reverse proxy's body limit for that
  route (nginx `client_max_body_size`, and `proxy_request_buffering off` to
  stream it) or the proxy rejects it. Upload progress is only determinate over
  HTTPS with HTTP/2 or newer. Over plain HTTP the browser sends the file directly
  with no progress bar. Over HTTPS behind a proxy that speaks HTTP/1.1 to the
  browser, streaming fails and the page retries by sending the whole file, also
  without progress.
- **A paired peer can read and change this host's backup settings**: the
  `/api/backups` routes are forwardable like the rest of the API, so a connection
  is as powerful over backups (destinations, S3 keys it can overwrite, restores)
  as it is over stacks. See [Connected servers](#connected-servers).
