# Night Desk roadmap

Night Desk is a complete daily-paper service that stands on its own and works with
any agent, or none. What exists today: gathering and source checks in an isolated
worker, drafting with OpenAI-compatible models or Claude, the draft and review
protocol over HTTP, MCP and signed webhooks, edition schemas v1 and v2, coverage
lean, web push, an optional audio edition, and an installable, offline-capable
reader with a reading view that uses the worker's copy of a story, or fetches
the page on its first open when the worker kept none. How it is built is in
[design.md](design.md).

The worker handles model calls, feeds and publisher pages during gathering.
The server can fetch a missing page on first open and run optional GNews API
searches. Fetched text stays data, facts come from code, and the edition contract
and stored data keep the [upgrade promise](upgrading.md).

## Next

In this order (maintainer, 2026-12-14):

1. More looks, each a stylesheet over shared tokens.
2. Connect gathering and the reader to the optional [GNews API](configuration.md#gnews-api)
   searches and shared quota on the server. Show the original publication time.
   The free plan is for non-commercial papers and runs 12 hours late
   ([#112](https://github.com/irashack/night-desk/issues/112)).

A reader with several papers of their own has shipped: the operator names the same
reader on each paper, and the reader edits each one
([#111](https://github.com/irashack/night-desk/issues/111)).

Fetch on first open (decided by the maintainer on 2026-12-14) has shipped: the
server fetches a story's page once, through the guarded client, and keeps it
with the paper's snapshots. The reader's place stays per device (decided
2026-12-14).

## Decided, no change planned

- The default deadline policy stays `hold` (maintainer, 2026-12-14).
  `publish-unreviewed` remains an opt-in per paper.
- NewsAPI is not planned: its free plan forbids production use, and the paid plans
  cost too much for a personal paper (terms read 2026-12-23,
  [#112](https://github.com/irashack/night-desk/issues/112)).

## Later

- Creating a paper from the reader. Today the operator declares each paper. A paper
  costs gathering and model use, so this needs a limit the operator sets.
- Offline copies of more than the default paper in the browser.
- The section editor's history: the paper already keeps 50 numbered editorial
  revisions with restore, and sections have `required`, `find_sources` and `lean`
  flags, but `/sections` shows neither; an undo or recent-changes panel and the
  flags as toggles.
- One gathering worker for several papers: one process looping over several
  worker keys, sharing its models and host cool-off, instead of one container
  per paper.
- The markets box in a section of the operator's choice; today it shows only in a
  section keyed `economy`, which standalone papers do not have.
- `nightdesk accounts role` (make an account an administrator or a reader without
  the web page) and `nightdesk key rotate` (issue a matching key, revoke the old).

## Credits

- [MuckScraper](https://github.com/grregis/MuckScraper) by grregis (MIT): wire-copy
  detection by text overlap, checking generated text against its sources,
  resolving site-limited Google News feeds to publisher URLs, keeping opinion in
  its own lane, fast and writing model tiers, bylines from JSON-LD, holding back
  repeats, ingestion filters and headline truncation rules. Ideas are credited
  here; ported code keeps MuckScraper's MIT notice (see
  [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md)).
- [Ground News](https://ground.news/): the coverage bar and blindspot ideas.
- [Langfuse](https://langfuse.com/) and [OpenTelemetry](https://opentelemetry.io/):
  tracing model calls; Langfuse is optional, through OTLP.
- [Meilisearch](https://www.meilisearch.com/) was considered for search and
  declined in favor of SQLite full-text search, to keep one binary and one
  database.

Night Desk ships no outlet ratings. Operators who enable coverage lean import
ratings from a source they are licensed to use;
[AllSides](https://www.allsides.com/media-bias/media-bias-ratings) is one example,
under its own terms.
