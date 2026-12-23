# Upgrading Night Desk

The upgrade promise: a minor release never breaks stored configuration,
editorial revisions or reader notes. Breaking changes belong only in a major
release and must be named in its release notes. Compatibility fixtures built from
existing databases, and restore tests, enforce this promise.
Edition schema v1 remains accepted alongside v2 permanently.

Database migrations are embedded and **forward-only**. `serve`, `migrate`, `key`,
`backup`, `accounts` and `quality` open the database and apply pending migrations. `check` validates
configuration without opening the database; it does not prove that an older
binary can use a database migrated by a newer one.

For each upgrade:

1. Read the release notes; record the running image digest and configuration.
2. Using the **old image**, run `nightdesk backup /backups/pre-upgrade --config
   /data/config.yaml` with a fresh destination mounted outside the data directory.
   Save the corresponding config, OIDC secret (if any) and reader subject files separately.
   Keep an independent off-device copy; hard-linked image backups share disk risk.
3. Stop the server and workers, select the new image digest, run `nightdesk check
   --config /data/config.yaml`, then start it. Startup applies migrations. Verify
   sign-in, archived editions and images, and the agent or worker's access before
   discarding the backup.

Rollback means **restore the pre-upgrade backup**, then run its matching old
image and configuration. Stop every writer, restore `nightdesk.db`, `images/` and
`vapid.key` (when present, at mode 0600; without it readers must turn notifications
on again) into a fresh directory, restore matching config and secret files,
and repoint the persistent mount. Never overlay an active WAL database or carry
its old sidecars into the restore. Merely selecting an older image does not undo
a migration. Changes made since the snapshot are absent after rollback.

## Release notes that need action

### 0.21: GNews searches (opt-in)

Nothing changes until you add a key and a search. Back up first: startup applies
migrations `033_gnews_api` (a shared request counter and each search's last start)
and `034_story_times` (where a candidate came from, and when an edition's GNews
stories were published).

To turn [GNews](configuration.md#gnews-api) on, in this order:

1. Update the server and every gathering worker to 0.21. An older worker keeps
   working but never asks for a search.
2. Put the key in a private file and name it in `server.gnews_api.key_file`. Only the
   server needs the key and HTTPS access to `gnews.io`. Back the file up separately.
3. List searches under a paper's `gnews_api`, run `nightdesk check`, and restart
   the server.

Each search makes at most 12 requests a day, and all papers together at most 100.

**Going back to 0.20.** First remove `server.gnews_api` and every paper's
`gnews_api`: 0.20 does not know these settings and refuses to start with them. Then
restore the pre-upgrade backup as described above. If you cannot lose what was
published since, 0.20 also runs on the upgraded database: it was tested reading,
gathering, publishing, correcting and backing up there, and moving to 0.21 again
afterwards. While 0.20 runs, GNews stories show no publication date, and stories in
editions it publishes stay undated after you return to 0.21.

Restoring a backup also restores the request counter. Leave searches off until the
next midnight UTC, so the same requests are not spent twice.

### 0.20: several papers for one reader

- **Check your `readers` lists before upgrading.** A reader named by `subject` or
  `subject_file` on several papers used to own only the first. Now they can read
  and edit all of them, including any they previously read through a group.
  Remove unintended grants. For read-only access in OIDC and proxy modes, use a
  `group` alone. In local mode, keep the intended readers explicitly listed on
  private papers. **An empty list gives every local account access.**
  With one paper per reader, access is unchanged. No migration is needed.
  Saved stories, notifications and audio choices stay with their paper.
- A page's forms and buttons now name the paper they were shown for. If you reorder
  `papers` so that `/` becomes another paper, a page still open from before the
  reorder is refused (nothing is saved) instead of changing the new default paper.
  Pages opened before the upgrade carry no name and cannot be checked, so ask
  readers to reload before you reorder papers.
- Offline, the address of a paper other than the reader's default one (`/p/{paper}/`,
  where a headline notification leads) no longer shows the saved default paper. It
  says that paper is not saved and links to the saved one.

### 0.14: audio edition (opt-in)

Nothing changes until you opt in. Migration `028_edition_audio` adds an empty
table, and the first start writes `data_dir/audio-url.key`. To turn the audio
edition on, add `server.audio` and `audio: true` to a paper (see
[Configuration](configuration.md#audio-edition)), allow the server to reach the
speech service, and, behind an authenticating proxy, let `/audio/` through. Rendered
files under `data_dir/audio/` and the URL key are regenerable: backups need not
keep them, and a rollback to 0.13 simply ignores them.

### 0.9: feedback names readers by an opaque id

`GET /api/v1/feedback` (MCP `get_feedback`) no longer returns `reader_issuer`
and `reader_subject`: any `read` key could see readers' sign-in identities, which
the agent API must never serve. Each event now carries `reader_id`, an opaque id
that is stable for one reader of one paper, differs between papers and cannot be
turned back into the identity. This is a deliberate exception to the upgrade
promise, made for privacy. If your agent grouped feedback by issuer and subject,
group it by `reader_id` instead. Migration `024_reader_ids` stores the random key
behind the ids in the database, so restoring a backup keeps them stable.

### 0.4: reader sign-in modes

Nothing changes for an existing installation. A configuration with `server.oidc`
and no `server.auth` keeps signing in through OIDC exactly as before, and its
sessions stay valid. Migration `023_local_accounts` adds empty tables for local
accounts, invites and passkeys. Expired sessions are now deleted hourly.

To move an existing installation to another mode:

- **To `local`.** Replace `server.oidc` with `auth: {mode: local}` (and optionally
  `local: {passkeys: true}`), remove each reader's `issuer`, and either name the
  usernames you will create (`readers: [{subject: alice}]`) or leave `readers: []`
  so every account reads the paper. Restart, open `/setup` with the code from the
  log, and invite the others. Readers' past feedback and notification subscriptions
  belonged to their OIDC identities, so they do not carry over; each reader turns
  notifications on again.
- **To `proxy`.** Replace `server.oidc` with the `proxy` settings, and change each
  reader to the user name (or group) your proxy sends, without `issuer`.
- **To `none`.** Replace `server.oidc` with `auth: {mode: none}` and remove
  `readers`. Keep the server on a private address.

Changing the mode needs a restart and signs everyone out.

See [installation](install.md) for container mounts, backup commands and restore
checks. Preserve backups until the new release has been verified on your papers.
