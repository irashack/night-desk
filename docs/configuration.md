# Configuration and protocol reference

The [install guide](install.md) walks through a first paper. This page is the
reference for the server configuration, the reader, editions, webhooks and the
event stream.

## Server and papers

The backend implements the agent API, drafts, candidates, events, retained
images, feedback retrieval, the deadline scheduler and administrative commands,
plus the reader app. The gathering worker fetches feeds and articles and calls
models. The server handles optional GNews API searches and can fetch a missing
story when a reader opens it.

Start with a private YAML configuration (relative server paths resolve to this file).
This example is for running the binary directly; in a container, use
`listen: "0.0.0.0:8080"` and `data_dir: .` with the configuration in `/data` (see
[Container image and rollback](#container-image-and-rollback)):

```yaml
server:
  listen: "127.0.0.1:8080"   # bare metal; containers need 0.0.0.0:8080
  public_base_url: https://paper.example
  data_dir: data
  session_lifetime: 720h
  group_session_lifetime: 24h   # how long sign-in's group membership counts
  auth:
    mode: oidc                    # oidc, proxy, local or none: see Reader sign-in
  oidc:
    issuer: https://identity.example
    client_id: nightdesk
    client_secret_file: oidc-client-secret
    scopes: [openid]
papers:
  - id: daily
    masthead: The Daily
    push_headline: false  # Include the lead headline in device notifications.
    place: Chicago
    agent_role: author            # author, reviewer or none
    deadline_policy: hold         # hold or publish-unreviewed
    draft_lead: 90m               # worker drafting window before deadline
    brief: Prefer primary sources and explain what changes for the reader.
    deadline: "06:30"
    motto:
      guidance: A verified line from a philosopher or a Greek maxim.
    look: broadsheet
    timezone: America/Chicago
    units: imperial               # imperial (°F, mph) or metric (°C, km/h)
    locale: en-US                 # language and region of news searches
    latitude: 41.88
    longitude: -87.63
    sections:
      - key: economy
        title: Economy
        required: true
        brief: Focus on household costs and local effects.
    boxes: {weather: true, sun: true, solunar: true, markets: false}  # markets: in the section with markets: true, else one keyed economy
    readers:
      - issuer: https://identity.example
        subject_file: /run/secrets/reader-subject
        # Or instead of subject_file: subject: stable-reader-subject
      - issuer: https://identity.example
        group: household          # everyone in this provider group reads it
```

```sh
nightdesk serve --config nightdesk.yaml
nightdesk migrate --config nightdesk.yaml
nightdesk key issue daily --label Writer --config nightdesk.yaml
nightdesk key issue daily --label Worker --worker --config nightdesk.yaml
nightdesk key list daily --config nightdesk.yaml
nightdesk key revoke KEY_ID --config nightdesk.yaml
nightdesk backup /backups/nightdesk-2026-10-27 --config nightdesk.yaml
```

Administrative commands default to `nightdesk.yaml`. Key issuance prints the
secret only once to stdout; save it directly to your agent's secret store. Key
metadata (including its revocation id and capabilities) is available through
`key list`. Keys default to `read,publish,edit,review`. Use `--capabilities read,publish` to select an explicit
set, or `--worker` for `read,gather,draft`. The worker preset cannot publish or
edit a paper. Capabilities are `read` (paper, feedback, editions and candidates),
`publish` (edition publication), `edit` (paper edits and restore), `review` (draft
review), `gather` (candidate writes), and `draft` (draft writes).

Put the service behind an HTTPS reverse proxy. Authenticate agent requests with
`Authorization: Bearer <key>`. Author papers may publish with
`PUT /api/v1/editions/YYYY-MM-DD`; reviewer and none papers publish their current
draft through `POST /api/v1/drafts/{date}/publish` after review, or through the
deadline policy. Inspect `GET /api/v1/paper` for current rules and
`GET /api/v1/feedback?after=0&limit=100` for feedback. The next cursor is
`next_cursor`; `events` is always an array. Each event names its reader only by
`reader_id`, an opaque id that stays the same for one reader of one paper and
cannot be turned back into the reader's sign-in identity. Failed image retention yields warnings,
not a failed publication. Reader rendering must use the local `edition_images`
associations, never remote URLs. Image downloads also have an eight-million-pixel
decoded limit to bound decompression costs.

Paper changes reload on SIGHUP or within ten seconds of an mtime change. Invalid
reloads keep the previous snapshot. Server settings require a restart; changing
them rejects the entire reload rather than silently moving the live database or
listener. The OIDC secret file is read at startup, when provider discovery also
runs. Register `<public_base_url>/auth/callback` as the provider's redirect URI.

### Reader sign-in

`server.auth.mode` chooses how readers sign in. The papers' `readers` lists still
decide what each one reads.

| Mode | Who a reader is | Use it when |
|---|---|---|
| `local` | A password account kept in the database, with optional passkeys. | You want no identity provider. The default for a new `init`. |
| `oidc` | The verified issuer and subject from your OIDC provider. | You run Pocket ID, Authentik, Keycloak or similar. |
| `proxy` | The user your reverse proxy signed in, from a header it sets. | Authelia, oauth2-proxy, Tailscale Serve or similar already guard the site. |
| `none` | One reader, with no sign-in at all. | A private network with one reader. |

Without `server.auth`, a configuration with `server.oidc` keeps signing in through
OIDC, so existing installations need no change, and one without it uses `local`.
Settings for a mode other than the one chosen are refused, as is `server.oidc` in
any mode but `oidc`. Changing the mode needs a restart and signs every reader out:
a session from one mode never counts in another.

**`local`.** Readers sign in with a username and password. Passwords are hashed
with argon2id (19 MiB, two passes) and must have at least 10 characters.

```yaml
server:
  auth:
    mode: local
    local:
      passkeys: true          # readers may add passkeys and sign in with them
      invite_lifetime: 72h    # how long an invite or reset link works (default 72h)
```

- **First run.** While there is no account, `serve` prints a one-time setup code in
  its log (`docker logs nightdesk`) and every page leads to `/setup`, which asks for
  that code, then creates the first account. That account is an administrator.
- **Inviting readers.** An administrator opens **Readers** in the Menu and creates an
  invite link. It works once, until `invite_lifetime` runs out. The reader chooses
  a password, and a username unless the administrator gave one. A username that a
  paper's `readers` list names can only be taken through an invite made for that
  name, so whoever holds a general invite cannot claim it first.
- **Resets and removal.** The same page creates password-reset links, makes another
  account an administrator or a reader, and removes accounts. Using a reset link
  sets a new password, removes the account's passkeys and ends all its sessions, so
  nothing an intruder added survives it. Removing an account ends its sessions,
  passkeys and notifications; its feedback stays with the paper. The last
  administrator cannot be removed or demoted.
- **What each account reads.** A paper whose `readers` list is empty is read by
  every account. To keep a paper to some accounts, name them:
  `readers: [{subject: alice}]` (omit `issuer` in this mode). An account can edit
  every paper that names it. The first appears at `/`. If no paper names a local
  administrator, they can edit the first open paper. Other accounts can read
  open papers without editing them. See
  [Several papers for one reader](#several-papers-for-one-reader). Local accounts have no groups.
- **Passkeys.** With `passkeys: true`, each reader may add passkeys under
  **Account** (which asks for their password again) and use **Sign in with a
  passkey**. Browsers allow passkeys only on
  `https` or `localhost`, for a domain name, so they stay off (with a warning in the
  log) when `public_base_url` is an IP address. Moving to another domain makes
  existing passkeys stop working; passwords still work.
- **Throttling.** After five failed passwords, an account waits a doubling delay
  before its next try, up to fifteen minutes; a success clears it, and there is no
  permanent lockout. A client connecting from a public address is throttled by
  address as well. Behind a reverse proxy every request comes from the proxy's
  private address, so accounts are throttled on their own.
- **From the command line.** `nightdesk accounts list`, `accounts invite`,
  `accounts reset <username>` and `accounts remove <username>` do the same for a
  headless install. A reset link is how to recover a lost administrator password.
  An invite used while there is no account creates an administrator.

**`proxy`.** The reverse proxy authenticates and sends the user's name in a header.
Night Desk believes that header only from the addresses in `trusted_proxies`. A
request from anywhere else is never signed in, whatever headers it carries, so do
not list a range that untrusted clients can connect from.

```yaml
server:
  auth:
    mode: proxy
    proxy:
      user_header: Remote-User         # required
      groups_header: Remote-Groups     # optional, comma-separated
      trusted_proxies: ["172.18.0.0/16", "127.0.0.1"]
papers:
  - id: daily
    readers:
      - subject: alice                 # the proxy's user name; omit issuer
      - group: family                  # needs groups_header
```

Configure the proxy to **replace** these headers on every request, so a client
cannot supply its own; Night Desk refuses a request carrying either header twice,
or more than 512 groups.
Sessions follow the header: when it names someone else, or the groups change, the
old session is not used. There is no sign-in page or sign-out in this mode; sign
out at the proxy. `trusted_proxies` may not contain `0.0.0.0/0` or `::/0`.
Native apps call the [reader API](reference/reader-api.md) with a bearer token and
no proxy cookie: to use one, let `/api/reader/` through the proxy without its
sign-in (the token authenticates those requests, and Night Desk ignores the user
header on them), and keep every other path behind it.

**`none`.** There is no sign-in. One reader reads every paper (the first is theirs
and its sections are editable) and every page shows a banner saying so. Night Desk
holds model keys and fetches URLs, so an open public instance would let anyone spend
your model budget. `serve` and `check` therefore refuse a `listen` address that is
not loopback, private (RFC 1918, unique local IPv6), link-local or CGNAT (Tailscale's
100.64.0.0/10). For `0.0.0.0` or `::` they look at this machine's addresses: inside
a container these are private, so the container's usual `0.0.0.0:8080` passes,
while a host with a public address fails. Publishing the port does not change what
the container sees, so publish it only to a private address (for example
`--publish 127.0.0.1:8080:8080`). They also refuse a `public_base_url` that may be
public: anything but `localhost`, a loopback or private address, or a name ending
in `.local`, `.lan`, `.home.arpa`, `.internal` or `.localdomain`. As a last guard,
requests from a public client address are refused with 403. To serve a public
address anyway, set:

```yaml
server:
  auth:
    mode: none
    none:
      acknowledge_public_access: true   # anyone who reaches it reads and edits the paper
```

`readers` must be empty in this mode.

`brief` and section `brief` are optional editorial guidance (at most 2000 and 600
characters respectively). Optional `motto.guidance` is the motto policy (at most
2000 characters); omit `motto` to tell the agent to omit it. All guidance is trimmed,
non-empty plain text, without control characters, HTML tags or Markdown links.
`deadline` is a quoted `HH:MM` local target in the paper's timezone. `agent_role`
is `author` (default), `reviewer` or `none`; `deadline_policy` is `hold` (default)
or `publish-unreviewed`; `draft_lead` is the worker's drafting window before the
deadline (default `90m`, at most 24h). At the deadline the server scheduler applies
the policy to that day's draft: `publish-unreviewed` marks a reviewer paper's
edition unreviewed, while a `none` paper publishes normally. The worker drafts
reviewer/none papers during `draft_lead` and can catch up on a missed deadline
before local midnight. With no models configured, it drafts from gathered
headlines, excerpts and links. Author papers are written by their agent. `GET /api/v1/paper` serves these fields, masthead and optional place,
sections and their briefs, sources, retention, reader notes and enabled boxes;
absent optional fields are omitted. See the generic writing pipeline in
[integrations/hermes](../integrations/hermes/README.md).

`units` is `imperial` (the default: °F and mph) or `metric` (°C and km/h) for the
weather box. The markets box (`boxes.markets`, filled by the agent) shows in the
section with `markets: true`, at most one, or else in a section keyed `economy`.
`locale` is a language and region such as `en-GB` or `de-DE` (default
`en-US`), used for the paper's Google News searches (`google_news` sources and the
search a `find_sources` section starts with), so they return that edition's
stories. The reader itself stays in English.

Sources, retention and coverage lean are operator configuration:
`papers[].sources` or `papers[].sections[].sources` accept `feed`, operator-only
`opml` and site-limited `google_news` sources; an omitted section list inherits the
paper's sources and an explicit empty list disables gathering there. When several
sections inherit, each paper feed is read once and every story goes to one of
them: the section whose title its headline names, otherwise the one holding the
fewest so far, so each inheriting section gets stories. With models, the
section-fit pass may then move a story to whichever inheriting section suits it
best. A section with `find_sources: true` and no sources of its own finds them: on
the next run it
gathers from a Google News search on its title as well as the paper's feeds, and a
worker with models asks its fast model (prompt `find-sources`) at most daily for
publications' feeds, keeping up to five that it fetched and parsed itself; three
verified feeds retire the search. Sections added from the reader set it.
`retention_days` defaults to 14 (1–90); the server removes older snapshots hourly, whether or not a worker is running. `gather.allow_private` lists exact
`host:port` exceptions for local feed services (and webhook receivers). Only that
service's own feed, pages and redirects lead the worker to it; links and redirects
from public feeds and pages are refused. `papers[].filters` drops junk
before its page is fetched: built-in rules for betting picks, fantasy advice,
roundups and editorial cartoons (each may be listed in `disabled`), plus
`blocked_outlets` (feed name, or URL host and its subdomains) and
`blocked_keywords` (whole-word headline phrases). The quality report and operator
page count drops by rule. `lean.ratings_file` points at the
ratings file and a section's `lean: true` enables its coverage bar. Night Desk ships
the ratings format and `nightdesk ratings import` but no ratings: use a ratings
source you are licensed to use and keep its attribution (AllSides, for example,
only under [its own terms](https://www.allsides.com/media-bias/media-bias-ratings)).

Each reader must provide exactly one of `subject`, `subject_file` and `group`. A subject file
must use an absolute path and contain a non-empty subject after trimming whitespace.
It is read at load/reload; missing, unreadable or invalid files reject the whole
snapshot, and duplicate detection uses the resolved issuer/subject pair. File
contents and reader configuration are never served by the agent API. After rotating
only a subject file, send SIGHUP to reload it (the periodic watch tracks YAML mtime).

### GNews API

This optional source is separate from Google News RSS. Use it for topics that
can wait. The [Free plan](https://gnews.io/pricing) delivers news **12 hours
late**, returns up to ten articles per search and cuts content to 250 characters.
Use it only for **personal, non-commercial papers**. Read the
[terms](https://gnews.io/terms) and respect each publisher's rights. The server
discards the snippet and content. It returns the title, publisher, link and
original publication time so the worker can fetch the public page through the
guarded client.

Add these fields to your existing configuration, using a key dedicated to this
installation. The example assumes a section named `games`.

```yaml
server:
  gnews_api:
    key_file: gnews-key
papers:
  - id: daily
    gnews_api:
      - query: chess
        section: games
      - query: '"high-speed rail" OR transit'
```

Keep the key in a private file outside version control, one line, readable by
the server. Relative paths resolve beside the YAML file. Restart the server
after adding or rotating the key. Omitting the key or leaving the file empty
turns this source off. A configured file that cannot be read fails validation.
Only the server needs HTTPS access to `gnews.io` for search.

The operator chooses the searches. GNews receives the query and the supported
language from the paper's `locale` (default English). An unsupported language
leaves the search unrestricted. Use 1–200 characters. Separate words, quoted
phrases, operators and parenthesized groups with single spaces. Use double
quotes around words containing punctuation or combining marks such as vowel
signs. Put `AND` and `OR` between terms and `NOT` before a term. See
[query syntax](https://gnews.io/docs/query-syntax). An explicit `section`
targets that declared key. Omit it to use sections that inherit paper sources.
Searches pause if an edit removes their target or leaves no inheriting section
for an untargeted search.

The worker asks after it has read the paper's feeds, so a story found in both
keeps the feed's copy. A GNews story carries its publication time to the writer
and shows it in the reader. When a search cannot run because the requests are
used up, the key is refused or GNews is unavailable, the worker logs one line and
the paper's other sources carry on.

The [limits](https://gnews.io/docs/error-handling) apply across all papers.
Each worker request can start one search, the least recently started one due
for that paper. With N configured searches across the installation, each waits
at least `max(2 hours, N × 24 hours / 100)` between starts. Ten searches, for
example, wait at least 2 hours 24 minutes each. Polling more often cannot
shorten that interval.

SQLite counts attempts, including timeouts, before sending them. The server
spaces requests at least one second apart and pauses for a minute on HTTP 429.
Only the request that receives a 429 reports `rate_limited`. Requests during
the pause or normal spacing return `not_due` with the next eligible time.
After 100 requests or a provider quota refusal, the worker endpoint reports
`quota_used` with the next reset at midnight UTC. Restarting the server or
changing the key preserves the count. Other installations cannot share this
ledger. If you restore an older backup, leave this source off until the next
reset to avoid spending the same requests twice.

### Several papers for one reader

To give a reader a second paper, declare it like the first and name the same reader
in both `readers` lists. Each paper has its own schedule, sources, agent key and
worker. Plan for the extra gathering and any model use you enable.

```yaml
papers:
- id: daily
  # ...
  readers: [{issuer: https://id.example, subject: reader-one}]
- id: chess
  # ...
  readers: [{issuer: https://id.example, subject: reader-one}]
```

- **Ownership.** A reader owns each paper that names their identity (issuer and
  subject, including a subject loaded from `subject_file`). All owners can edit
  the same sections and change the paper's audio setting when offered. In OIDC
  and proxy modes, use a `group` to grant read-only access.
- **Default paper.** The switcher lists owned papers first, then other readable
  papers, in configuration order within each set. The first appears at `/` and
  the others at `/p/{paper}/`. Reordering `papers` can change the default. The
  browser saves only the default paper for offline reading.
- **Personal choices.** Each reader has their own votes and Saved list for each
  paper. Turn notifications on separately for each paper on each device.
- Readers cannot create papers themselves.
- Without sign-in (`auth.mode: none`) the one reader reads every paper and edits only
  the first.

### Group readers

A `group` reader admits every identity from that issuer whose ID token lists the
group in its `groups` claim, an array of group names (Pocket ID, Authentik and
Keycloak, with a groups mapper, send one). When any paper has a group reader,
sign-in also asks for the `groups` scope, or you can list `groups` in
`server.oidc.scopes` yourself. The claim is stored with the session; duplicate
issuer/group pairs on one paper are rejected.

In `proxy` mode the groups come from `groups_header` instead, on every request, and
a group reader omits `issuer`. The rules below are the same, except that membership
is re-read whenever the header changes rather than only at sign-in.

- A session reads the papers that name its subject first (the first of them
  served at `/`), then every paper one of its groups reads, each in configuration
  order. A paper that names the subject stays the reader's own even if a group reads
  it too. A reader with only group papers gets the first one at `/`. The others
  are at `/p/{paper}/` (with `/p/{paper}/e/{date}`, `/archive`, `/search`), and the
  menu bar shows a switcher between them.
- Group readers read, search, give feedback and turn on notifications. Editing
  sections and the audio switch stay with the paper's subject readers.
- Membership is as of sign-in. It counts for `server.group_session_lifetime`
  (default `24h`) from sign-in, whatever `session_lifetime` is. After that, a
  subject reader keeps their own papers, and the switcher's group papers ask them to
  sign in again; a reader with no paper of their own is asked to sign in again at
  once. Signing in reads the groups afresh, so someone removed from the group in
  the provider loses the paper within that time. Removing the `group` reader from
  the configuration takes effect at once. A groups claim that is not a list of
  names (at most 512, each at most 256 bytes) grants no group and does not block
  sign-in.
- A session that signed in before any paper had a group reader (or before
  v0.2.0) has no recorded groups. Like a session whose membership has run out, it
  gets the sign-in page, not a 404, for any paper a group of its issuer reads, and
  signing in returns it to that page. A 404 stays for papers the session's current
  groups don't include.
- Notifications are per paper. Each sign-in refreshes the groups that reader's
  push subscriptions carry, and each push rechecks that the reader still reads the
  paper, by subject or by those groups. A removed member who never signs in again
  keeps getting notifications until the group reader is removed
  from the configuration or the device unsubscribes; opening it asks for sign-in.
- The agent API is unchanged: a shared paper has its own agent key like any other.
- Only the default paper (at `/`) is saved for offline reading. A headline
  notification (`push_headline`) opens its own paper; an empty one opens the paper
  that announced the newest edition among those the reader turned notifications on
  for (through `/push/open`). Offline, `/push/open` and the default paper's own
  address show the saved paper; another paper's address says it is not saved and
  links to the saved one.

Health checks use `GET /healthz`. SIGTERM allows ten seconds for requests to
finish. Backups require a fresh destination outside the data directory and include
a consistent SQLite database plus immutable images (hard-linked where possible).
Retain and restore both together; hard-linked backups are not protection against
disk failure. Restore while stopped by copying the database and images into a
fresh data directory, never over a running WAL database.

## Webhooks

Each paper may declare operator-managed wake-up webhooks:

```yaml
papers:
- id: daily
  # ...the rest of the paper configuration...
  webhooks:
  - url: https://agent.example/nightdesk
    secret_file: /run/secrets/nightdesk-webhook
    events: [draft.ready, review.requested, edition.published, feedback.new]
```

Omit `events` to receive every event. An explicit list must be non-empty and
contain only the four supported types, without duplicates. URLs must be HTTPS
without credentials or fragments and unique within a paper. `secret_file` must
be absolute; its contents are loaded with the configuration and never returned
by the agent API. The file contains one UTF-8 secret per line (current first,
previous secrets afterwards during rotation), without surrounding whitespace or
blank lines, at most 64 KiB total. Reload the configuration after rotating it
(SIGHUP also reloads unchanged YAML). Invalid reloads retain the previous snapshot.

Requests are JSON POSTs with `id`, `paper`, `type`, `at` (UTC RFC3339), and `data`.
Draft events carry `{ "date": "YYYY-MM-DD", "revision": 1 }`, publication events
carry `{ "date": "YYYY-MM-DD" }`, and feedback wake-ups carry `{}`. Read new reader
feedback through the feedback API; the webhook does not expose reader identity.
A submitted draft emits `draft.ready`; reviewer papers also emit
`review.requested`. Entering `in_review` emits `review.requested`. Every publication
path emits `edition.published`. Feedback wake-ups coalesce to one event per paper
per UTC minute, while every feedback entry remains available in the feedback API.

Headers are `Night-Desk-Event`, `Night-Desk-Delivery` (the event ID),
`Night-Desk-Timestamp` (Unix seconds), and `Night-Desk-Signature-256`. Verify each
`sha256=<hex>` signature against HMAC-SHA256 of the exact raw bytes
`<timestamp>.<body>` using your shared secret and a constant-time comparison.
During rotation the signature header contains a comma-separated signature for
each active secret. Reject timestamps outside a short tolerance (for example,
five minutes) and deduplicate event IDs. Retries retain the event ID and body;
each attempt receives a fresh timestamp and signature.

Events and deliveries are stored atomically with the triggering change. Delivery
resumes after restart. Network failures, HTTP 429, and HTTP 5xx retry after one
minute, doubling up to 24 hours, with at most 12 attempts including interrupted
ones. Other non-2xx responses fail permanently; redirects are not followed.
An interrupted attempt is eligible again after its one-minute lease. Delivery
uses the guarded fetch client: private destinations are refused unless their
exact `host:port` is listed under operator-controlled `gather.allow_private`.
Removing a webhook retires its pending deliveries. Secrets are resolved from
current configuration at each attempt, never stored in the outbox.

Agents without an HTTP receiver poll the same durable stream using a key with
`read` capability:

```text
GET /api/v1/events?after=<last-event-id>&limit=100
```

Omit `after` for the beginning of the paper's stream; `limit` defaults to 100 and
must be 1–500. The response is `{ "events": [...], "next_cursor": "..." }`.
Persist `next_cursor` after processing a page and pass it as the next `after`.
Empty pages retain the supplied cursor. Ordering follows database insertion
order, not the random 128-bit hexadecimal IDs. Cursors are scoped to the key's
paper; unknown or foreign cursors return an exact `after` validation error.
Polling works even when the paper has no webhook configured.

## Audio edition

An opted-in paper also gets a short spoken news update in the style of public
radio: an anchor reads the headlines, then talks a story or two through with
correspondents. Readers play it from the edition page and in the native app. It
is off unless the install names a speech service **and** the paper opts in:

```yaml
server:
  audio:
    provider: openai-compatible        # any POST {base_url}/audio/speech server
    base_url: http://kokoro-tts:8880/v1
    model: kokoro
    # key_file: tts-key                # a bearer token, for providers that need one
    # phonemes: true                   # keep [word](/phonemes/) marks (default: on for model kokoro)
    # voices: {anchor: af_heart, correspondent: am_michael}  # used when a paper names none
    # script_wait: 45m                 # how long to wait for the agent's script
    # retention_days: 30
    # offer: true                      # let each paper's reader turn it on or off (default)
papers:
- id: daily
  audio: true                          # the paper's default (needs server.audio)
  voice:                               # optional; the paper's agent may edit it
    anchor: {name: Isabel, voice: af_heart, speed: 1.05}
    correspondents:
    - {role: security, name: Michael, voice: am_michael, speed: 1.05}
    - {role: health, name: Bella, voice: af_bella, speed: 1.05}
    tone: warm, direct, practical; plain claims; one dry joke at most
    sign_off: Go make it a useful {weekday}.
    pronounce: {Knuth: nˈuθ}          # Kokoro (misaki) phonemes, applied to every turn
    speeds: {ceremony: 0.92}           # named speeds a script line may use
```

**The reader's choice.** With `server.audio` set, anyone who can edit a paper's
sections can turn audio on or off for the whole paper. If audio is off and no
owner has chosen yet, the newest edition offers Add audio and No thanks. The
Menu also has an Audio edition switch. Both forms work without JavaScript and
post to `/audio` for the default paper or `/p/{paper}/audio` for another paper.
The latest choice overrides `papers[].audio` and appears as `audio` in the agent's
paper. Setting `offer: false` hides both controls and restores the configured value.

[Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI) is the free choice: it
runs on a CPU (a five-minute update renders in two to five minutes on a few
cores) and its American voices `af_heart`, `af_bella` and `am_michael` make a
good cast. Avoid `af_nicole`, a whispered voice. `base_url` is the operator's, so
it may be a private address; the server sends it only the script's text. Kokoro
picks each voice's accent from its prefix (`a` American, `b` British); do not
blend an American and a British voice for one speaker.

**Where the script comes from.** After the paper publishes, its agent may submit
the update's script (`PUT /api/v1/editions/{date}/audio`, MCP `put_audio_script`,
Hermes `nightdesk_audio_script`; a `publish` key, and only for the paper's newest edition). The server
checks it against the published edition and answers 422 with each problem's path
and rule, or 202. A script is JSON, one entry per spoken turn:

```json
{"lines": [
  {"who": "anchor", "items": [], "text": "Good morning, it's Saturday, November twenty-eighth. I'm Isabel, and this is The Daily. The voices you'll hear are AI-generated."},
  {"who": "anchor", "items": ["pcloud-attack"], "gap": 0.7, "text": "Michael's on the security desk. Michael, how bad is it?"},
  {"who": "security", "items": ["pcloud-attack"], "text": "Honestly? We don't know yet. pCloud says it was contained quickly."}
]}
```

- `who` is `anchor` or a correspondent's `role`; without a voice block the cast is
  `anchor` and `correspondent`.
- `items` are the edition item IDs the turn draws on (`[]` for the greeting,
  transitions and sign-off).
- Errors: an unknown speaker or item; a capitalised name or a number (digits or
  words) that is not in the items the turn cites, the masthead, the place, a
  section title, the cast's names or the date; a turn under four words (speech
  engines garble a bare "Right."); a first turn that does not say the voices are
  AI; the first turn citing an opinion item without framing it as opinion; fewer
  than 3 or more than 120 turns, or a total outside 60 to 1,300 words.
- Warnings (style): more than three sentences in a turn, digits, parentheses.
- `gap` (0 to 2 seconds) is the silence before a turn; without it the renderer
  leaves 0.2 s for a reply, 0.35 s for a handoff to another voice and 0.8 s
  before a new story. `speed` (0.5 to 2, or a name from `speeds`) overrides the
  speaker's.
- Inline pronunciations such as `[Karen](/kˈɛɹən/)` reach a Kokoro provider and
  are read as the plain word elsewhere.

What reads well: turns of one to three sentences; the anchor asking the
correspondent a real question; contractions and named handoffs ("Thanks,
Bella"); reactions folded into full sentences ("Wait, four requests? That's
it?"); numbers as words; no abbreviations or parentheses. About 750 words is five
minutes. `GET /api/v1/editions/{date}/audio` reports the state (`off`, `waiting`,
`ready` with chapters, or `failed`) and why a stored script was not used (for
example, the edition was replaced and a cited item is gone).

If no valid script has arrived `script_wait` after publication, the server reads
the **headlines** instead: the anchor gives the date, the lead with its summary,
up to ten headlines and the sign-off, built from the edition by code with no
model. A script that arrives later replaces it.

**Rendering.** The server speaks each turn with the speaker's voice, trims the
speech engine's own edge silence, levels every voice to one loudness, joins the
turns with the gaps above, normalises the whole to −16 LUFS with peaks limited to
−1.5 dBFS, and writes FLAC (about 1.8 MB a minute; Safari on iOS 11 and later,
Chrome and Firefox play it) with a chapter per story. A failed render is retried
after 5, 10, 20 and 40 minutes, then left until the script, the edition or the
voice block changes. Only each paper's newest edition is rendered, and a render that finishes after
the edition, script or voice block changed is dropped for a fresh one. Files are
kept `retention_days` under `data_dir/audio/`; a missing file (a restore that
skipped that directory) is rendered again.

**ElevenLabs voices.** A paper may be spoken by ElevenLabs' hosted voices
instead of the install's service. The install adds an `elevenlabs` block and the
operator switches each paper on by itself; the paper's agent cannot:

```yaml
server:
  audio:
    provider: openai-compatible        # stays the default and the fallback
    base_url: http://kokoro-tts:8880/v1
    model: kokoro
    elevenlabs:
      key_file: elevenlabs-key         # the API key (sent as xi-api-key)
      # model: eleven_multilingual_v2  # the default; eleven_flash_v2_5 costs half the credits
      # voice: <voice ID>              # used for every role a paper's audio_voices leaves out
papers:
- id: daily
  audio: true
  audio_provider: elevenlabs           # kokoro (the default) or elevenlabs
  # audio_voices: {anchor: <voice ID>, security: <voice ID>}
```

With `audio_provider: elevenlabs` the paper's audio script goes to ElevenLabs
(`POST https://api.elevenlabs.io/v1/text-to-speech/{voice_id}`, 24 kHz PCM);
other papers' text never does. Each role's voice is the paper's
`audio_voices` entry, else `elevenlabs.voice`, else the account's own voices
(Voice Design or clones) in the order the API lists them, anchor first. That
last step reads `GET /v1/voices`, so the key needs the Voices read permission
as well as Text to Speech. A free account may use only its own voices through
the API: library and default voices answer 402. Kokoro's inline phonemes and
`pronounce` are not sent, and speeds are clamped to ElevenLabs' 0.7–1.2.

When ElevenLabs fails for any reason (no credits left, a refused voice or key,
unreachable), that edition is rendered by the install's service instead and
kept: the server does not spend credits retrying it. The log says which
provider spoke (`audio edition rendered … provider=elevenlabs`) and why a
fallback happened. ElevenLabs bills by character (on the free plan, 10,000
credits a month: about two five-minute editions on `eleven_multilingual_v2`,
about four on `eleven_flash_v2_5`). Its free plan is for non-commercial use
and asks that published audio credit ElevenLabs; check its terms before
offering it to readers.

**Playback and sign-in.** The edition page shows a player with chapters and
lock-screen controls; the reader API's edition has an `audio` object. The audio
file's URL carries a signature (`/audio/{paper}/{date}/{file}.flac?exp=…&sig=…`,
valid for 12 hours) rather than requiring the session cookie, because iOS hands
media to a player that does not send HttpOnly cookies, so a cookie-only check
loops an iPhone back to sign-in. The page's player asks `/listen/{date}` (with the
reader's session) for a fresh URL when its own has expired. The signing key is
`data_dir/audio-url.key`, made on first start; deleting it invalidates every
handed-out link. An authenticating proxy in front of Night Desk must let
`/audio/` through without its own cookie check for iPhone playback to work.

## Editions

Validate an edition offline with `go run ./cmd/nightdesk validate edition.json`.
Pass `--sections economy,health:required,...` after the filename to check a
paper's ordered sections and required sections; without it, only intrinsic
edition rules are checked. Warnings are printed but do not fail validation.

Regenerate both published JSON Schemas with `go generate ./internal/edition`.

Editions accept `"schema": 1` permanently, alongside `"schema": 2` (see
[v1](../schema/edition-v1.json) and [v2](../schema/edition-v2.json)). In v2 an item may
add a `byline` and `sources`: up to 12 objects with required `outlet` and `url`,
and optional `byline`. Outlets are at most 80 characters; bylines are at most
120. All text is trimmed, non-empty plain text. Source URLs follow the item's
HTTPS URL rules, must be unique within that item, and cannot repeat its own URL.
The v2 `opinion` kind appears after other items in its section with an Opinion
tag and cannot be the front-page lead. An opinion item may set `about` to the ID
of a story in the same edition and `stance` to its position in one line (at most
140 characters); the reader then shows it under that story as "Opinion on this
story", with the outlet's lean where the edition's ratings cover it, instead of in
the section's list. Opinion never counts as coverage. The new fields and kind are
rejected in v1 editions.

## Reader

Visit `/` and sign in as [Reader sign-in](#reader-sign-in) describes. OIDC
identities are the verified issuer and subject (or a provider group, see
[Group readers](#group-readers)), never email; configure them in the paper's
`readers` list. Unmapped identities see only “No paper for you yet”. A removed mapping takes effect on the
next online request after configuration reload.

The embedded reader has Pages, List and Reader layouts (Reader is a centered
single column with larger type), keyboard/swipe page turns, front-page shortcuts,
Auto/Light/Sepia/Dark modes, three themes (Lamplight, the default; Broadsheet;
Late Edition, with its own fonts), an archive with full-text search over past editions
and saved items, and per-item feedback. While reading, the only fixed control is a
one-row page bar (previous, the page's place with a link to the front page, next
and Menu); Menu opens Today, Archive, Sections, the modes, the theme, the layouts and Sign out.
The theme is remembered per paper on each device, and a paper not yet set follows
the last theme chosen. On a
desktop-width window the bar runs across the top beside Today and Archive, and the
paper widens: the front page sets the lead beside the section index and sections
set their stories in columns. A past edition's news lists up to three later articles
on the same story under "Since published", from candidates the gathering worker
stored after that date; without a worker there are none. A story found through GNews
shows when its outlet published it, and one published before the edition is never
listed as later coverage. Each story has "Read
here" beside its outlet link ("Fetch and read" while the paper holds no text for
it yet): it opens the reading view (`/read/<date>/<item>`),
the story's text set in the paper's type with a sticky "Back to the paper" bar
that returns to the story's page and an "Open at <outlet>" link. The text is the
gathering worker's stored copy of the page; when the worker kept none, the server
fetches the page the first time a reader opens the reading view (fetch on first
open), through the same guarded client as every other fetch, so it never reaches
a private address, and keeps the text with the paper's snapshots. Concurrent
opens share one fetch. A page that answers with no complete response, 429 or a 5xx is
tried again on an open an hour later; any other failure (another HTTP error, a
refused address, a page over 5 MB or with no text) is final, and the edition
then offers only the outlet link. Text that looks shorter than the piece (a
paywall or a page that needs script) carries a note saying so. A− and A+ set the
text size, and the place in each story is kept, per device, in the browser's
local storage, which signing out clears. Stored and fetched text lasts as long
as the paper's `retention_days`.

To keep the server from fetching pages, set `server.fetch_on_open: false`;
stories without a worker copy then keep only the outlet link, and the reading
view says it has no copy.

```yaml
server:
  fetch_on_open: false   # default true
```

Each story says where its claims were checked. The paper's header gives the time
the edition's source checks ran (in the paper's `timezone`) and how far they
reached: "12 of 15 stories compared; 2 details to double-check; 3 not checked".
A story whose
cited pages Night Desk had stored text for carries one line from those checks:
"Checked against Wire" (or "Wire and Herald", "Wire and 2 other sources",
naming only the outlets whose pages were stored) when every number, name and quotation it
looked for was there, or "N details to double-check", flagged with "!", listing
what was not found (a figure, a name, a quotation, a former title, a line that looks cut
off). A story with no stored copy of any cited page (never gathered, or the
fetch failed; the usual case on a link-only paper) says "Not checked", marked
with a dash rather than the "!" flag, since there is nothing the reader could
act on. When no story on the paper had a stored page to compare (a deployment
that gathers no pages), the header line and the "Not checked" marks are left
out; only details to double-check still show. The reading view repeats the line
with a short explanation. The line comes from the
record kept when the edition was last published (see
[Editions](#editions)), so a republished edition shows its latest checks and an
edition whose record is older than the paper's `retention_days` shows none. The checks are advisory and run on stored text only: they never
fetch a page, and a note means the check could not find something, not that it
is wrong.

Without JavaScript the complete edition remains readable as a list. Owners can
use Sections (`/sections` or `/p/{paper}/sections`) to add, rename, reorder and
remove sections and edit their one-line briefs. Each change creates an
editorial revision like an agent's `PATCH /api/v1/paper`. New sections find
their own sources on the next run. If another owner or agent has edited the
paper since the page opened, the server refuses the change and shows the
current sections.

Install through your browser's normal PWA controls. The browser saves the
default paper's latest edition and its images for offline reading. A front page left open
or resumed from the background checks for a newer edition when it returns to
view and reloads to it; when the server cannot be reached it says it is showing
the saved copy and names its date. "Notify me when the paper lands" in the Menu
sends that device a notification whenever a new edition is published (on iOS, only
in the Home Screen app) until it is turned off or the device signs out. By default the notification says only that the paper is ready.
Set `push_headline: true` on a paper to show its masthead and lead headline, including
on the lock screen. The server encrypts this content to the browser. Devices without
subscription keys and editions without a titled, non-opinion lead get the default
notification. Signing out removes the
session and clears Night Desk's offline caches. Offline devices cannot learn about
a server-side revocation until they reconnect. Avoid installing personal papers in
a shared browser profile.

The optional `place` label appears in the dateline. Sun and solunar events use the
paper's coordinates and timezone. Weather is optional and cached hourly. Pages
never wait on Open-Meteo: a stale forecast is served while it refreshes in the
background, and the last forecast is kept when Open-Meteo is unavailable. Only the
first page after the server starts waits, at most 200 ms, for a first forecast;
without one the box is omitted.

The app icons are generated from the SVG sources in `web/brand` with
`go run ./web/icon-gen`; see [the brand guide](brand/README.md).

## Usage metrics

`server.metrics` serves usage counts in Prometheus' text format on an address of
its own, so a dashboard can show whether readers open their papers:

```yaml
server:
  metrics:
    listen: ":9464"          # keep it off the public network: it needs no sign-in
    # hash_papers: true      # show papers as p-<8 hex digits> (for ids that are readers' names)
```

`GET /metrics` reports counters since the server started (use `increase()`):

| Metric | Labels | Counts |
| --- | --- | --- |
| `nightdesk_reader_opens_total` | `paper`, `what` (`edition`, `story`, `push`), `via` (`web`, `app`) | front pages and stories opened, and taps on a "paper landed" notification |
| `nightdesk_reader_feedback_total` | `paper`, `kind` (`up`, `down`, `save`, `unsave`) | feedback recorded |
| `nightdesk_audio_plays_total` | `paper` | audio editions started (the first byte, not each range request) |
| `nightdesk_audio_choices_total` | `paper`, `choice` (`on`, `off`) | readers turning the audio edition on or off |
| `nightdesk_paper_audio` (gauge) | `paper` | 1 while the paper gets an audio edition |

No metric names a reader. With `hash_papers`, the label is the first eight hex
digits of the SHA-256 of the paper id, so `printf %s daily | sha256sum` finds a
paper's series.

## Container image and rollback

Releases are tagged `vX.Y.Z`. Each release's container image is published to
`ghcr.io/irashack/night-desk` for linux/amd64
and linux/arm64. Deploy by the image's `@sha256:...` digest, not the mutable tag.

Mount writable storage at `/data`, owned by the container user (UID/GID 65532 by
default, or the user you pass with `--user`), and keep the configuration in it as
`/data/config.yaml` with `server.data_dir: .` and `server.listen: "0.0.0.0:8080"`;
`nightdesk init --dir /data` writes exactly this layout. (With `--auth none` it writes
`0.0.0.0:8080` only where all of the machine's addresses are private, as in a
container, and `127.0.0.1:8080` otherwise.) The image's default
command serves `/data/config.yaml`. The remaining root filesystem can be
read-only.

Run a released image pinned by digest. Before upgrading, run `nightdesk backup`
with the image you are running now and retain its configuration and secrets separately.
Migrations run automatically and move forward only. Rollback means restoring that
pre-upgrade backup into a fresh data directory and running the previous image;
see [upgrading](upgrading.md).
