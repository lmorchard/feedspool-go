# feedspool Manual

This is the operator's manual for `feedspool`. It covers every subcommand, the
configuration file, the SQLite data model, common recipes, and behavioral
gotchas. It is written for both human operators and LLM agents that need to
drive the tool.

For a project overview and installation, see [README.md](README.md).
For development workflow (build, lint, test), see [CLAUDE.md](CLAUDE.md).

## Table of Contents

- [Mental Model](#mental-model)
- [Quick Start](#quick-start)
- [Configuration](#configuration)
- [Global Flags](#global-flags)
- [Subcommand Reference](#subcommand-reference)
- [HTTP API](#http-api)
- [Multi-Site Directory Mode](#multi-site-directory-mode)
- [Data Model](#data-model)
- [SQL Recipes](#sql-recipes)
- [Workflow Recipes](#workflow-recipes)
- [Behavior Notes and Gotchas](#behavior-notes-and-gotchas)
- [Docker Reference](#docker-reference)
- [Custom Templates and Assets](#custom-templates-and-assets)
- [Exit Codes](#exit-codes)

## Mental Model

feedspool has three layers, and most confusion comes from conflating them:

1. **Subscription list** — an OPML or text file on disk. This is the *source
   of truth* for which feeds you care about. `subscribe`, `unsubscribe`, and
   `export` operate on it. `fetch` and `purge` can be told to operate
   *relative to* it.
2. **Database** (`feeds.db`) — a SQLite spool. Feed metadata, items, and
   unfurl metadata accumulate here as you fetch. Treat it as cache: any feed
   in the DB but not in your subscription list is leftover and a candidate
   for `purge`.
3. **Rendered site** — static HTML produced from the database by `render`.
   It can be regenerated from the DB at any time and is served by `serve` (or
   any static web server).

The flow is: subscription list → `fetch` → database → `render` → static
site → `serve`.

## Quick Start

```bash
feedspool init                                    # create feeds.db
echo "https://example.com/feed.xml" > feeds.txt   # subscribe
feedspool fetch --format text --filename feeds.txt
feedspool render --feeds feeds.txt --format text
feedspool serve                                   # http://localhost:8889
```

With a `feedspool.yaml` configuring `feedlist.format` and `feedlist.filename`,
the `--format`/`--filename`/`--feeds` flags become optional.

## Configuration

feedspool reads `./feedspool.yaml` by default. Override with `--config <path>`.
A missing file is silently ignored unless `--config` was specified.

Environment variables matching Viper's mapping rules are also honored.

Precedence (highest wins): CLI flag > environment variable > config file >
built-in default.

### Full configuration reference

```yaml
# Top-level
database: ./feeds.db        # Database file path
timeout: 30s                # Per-feed/URL fetch timeout
verbose: false              # Info-level logging
debug: false                # Debug-level logging
json: false                 # Default to JSON output

# Default feed list — used by subscribe, unsubscribe, fetch, purge, render
# when --format/--filename/--feeds are not provided
feedlist:
  format: ""                # "opml" or "text"
  filename: ""              # path to feed list file
  dir: ""                   # directory of feed lists; see Multi-Site Directory Mode.
                             # Mutually exclusive with filename.

fetch:
  with_unfurl: false        # Run unfurl in parallel with fetch
  concurrency: 32           # Max concurrent feed fetches
  max_items: 100            # Max items kept per feed

render:
  output_dir: ./build
  templates_dir: ""         # "" = use embedded templates
  assets_dir: ""            # "" = use embedded assets
  default_max_age: 24h      # Time window for items
  default_clean: false      # Wipe output dir before render
  default_min_items_per_feed: 5
  default_max_items_per_feed: 50
  feeds_per_page: 25        # 0 disables pagination

serve:
  port: 8889
  bind: ""                  # Listen address; "" is all interfaces
  dir: ./build
  api:
    enabled: false          # Mount the JSON API at /api/v1/
    token: ""               # Bearer token; prefer FEEDSPOOL_API_TOKEN

init:
  templates_dir: ./templates
  assets_dir: ./assets

unfurl:
  skip_robots: false        # If true, ignore robots.txt
  retry_after: 1h           # Re-attempt previously failed URLs after this
  concurrency: 32

purge:
  max_age: 30d
  skip_vacuum: false        # If true, skip VACUUM after purge
  min_items_keep: 10        # Keep at least N items per feed regardless of age

embed:
  base_url: http://localhost:11434  # Ollama by default; any /api/embed provider
  model: nomic-embed-text
  api_key: ""               # Hosted providers only; prefer FEEDSPOOL_EMBED_API_KEY
  batch_size: 0             # 0 = the model's own measured default
  num_ctx: 0                # 0 = the model's own measured default
```

`embed.batch_size` and `embed.num_ctx` default to `0`, meaning "use whatever
this model was measured to want" — the good values differ per model, so a
single number here would be wrong for most of them. Set them only to override.

Note: `8889` is the default port for both the bare CLI and the Docker image;
see [Docker Reference](#docker-reference).

## Global Flags

These apply to every subcommand:

| Flag | Short | Default | Description |
|---|---|---|---|
| `--config` | `-c` | (search `./feedspool.yaml`) | Config file path |
| `--database` | `-d` | `./feeds.db` | SQLite database path |
| `--verbose` | `-v` | false | Info-level logging |
| `--debug` | | false | Debug-level logging |
| `--json` | | false | Emit JSON instead of human text |

## Subcommand Reference

### init

Create or upgrade the database, and optionally extract embedded templates and
assets to disk.

**Usage:** `feedspool init [flags]`

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--upgrade` | false | Apply pending schema migrations to an existing DB |
| `--extract-templates` | false | Write embedded templates to `--templates-dir` |
| `--extract-assets` | false | Write embedded static assets to `--assets-dir` |
| `--templates-dir` | `./templates` | Target dir for template extraction |
| `--assets-dir` | `./assets` | Target dir for asset extraction |

**Side effects:** Creates `feeds.db` if missing; runs migrations; writes
files when `--extract-*` flags are used.

**Example:**

```bash
feedspool init
feedspool init --upgrade
feedspool init --extract-templates --extract-assets
```

### subscribe

Add a feed URL to your subscription list. Optionally autodiscover feed URLs
from a webpage.

**Usage:** `feedspool subscribe <url> [flags]`

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--format` | (config) | `opml` or `text` |
| `--filename` | (config) | Path to subscription file |
| `--discover` | false | Treat URL as a webpage; parse its HTML for `<link>` feed references |
| `--user-agent` | (unset) | Set the feed's User-Agent override in an OPML list; use `--user-agent=` to clear it |
| `--type` | (unset) | Set the OPML parser type to `rss` or `scrape` |
| `--selector` | (unset) | CSS selector required with `--type scrape` |

Per-feed options work only with OPML lists. Re-subscribing to an existing URL
updates its outline attributes instead of adding a duplicate. A scrape feed
requires both `--type scrape` and a non-empty `--selector`; setting `--type rss`
clears an existing selector. Scraping is explicit and cannot be combined with
`--discover`.

**Side effects:** Creates the subscription file if it does not exist; adds or
updates the URL. Makes a network request only when `--discover` is set. Does
not touch the database.

**Examples:**

```bash
feedspool subscribe https://example.com/feed.xml
feedspool subscribe --discover https://example.com/blog
feedspool subscribe --format opml --filename feeds.opml https://example.com/feed.xml
feedspool subscribe --format opml --filename feeds.opml --user-agent "Custom Reader/1.0" https://example.com/feed.xml
feedspool subscribe --format opml --filename feeds.opml --type scrape --selector "article.post" https://example.com/archive
```

### unsubscribe

Remove a feed URL from a subscription list. Does *not* delete items from the
database — use `purge --format <fmt> --filename <file>` for that.

**Usage:** `feedspool unsubscribe <url> [flags]`

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--format` | (config) | `opml` or `text` |
| `--filename` | (config) | Path to subscription file |

### fetch

Fetch feed content. Has three modes depending on arguments.

**Usage:** `feedspool fetch [url] [flags]`

**Modes:**

- **Single URL:** `feedspool fetch https://example.com/feed.xml`
- **From subscription file:** `feedspool fetch --format opml --filename feeds.opml`
- **Refresh DB:** `feedspool fetch` — refetches every feed currently in the database

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--timeout` | `30s` | Per-feed HTTP timeout |
| `--max-items` | `100` | Max items kept per feed |
| `--force` | false | Ignore stored ETag/Last-Modified; refetch even if 304 would be served |
| `--concurrency` | `32` | Max concurrent fetches |
| `--max-age` | `0` | Skip feeds last fetched within this duration |
| `--remove-missing` | false | (file mode) Delete DB feeds that are not in the subscription file |
| `--format` | (config) | `opml` or `text` (file mode) |
| `--filename` | (config) | Subscription file path (file mode) |
| `--feeds-dir` | (config: `feedlist.dir`) | Directory mode; see [Multi-Site Directory Mode](#multi-site-directory-mode) |
| `--with-unfurl` | (config) | Run unfurl in parallel with the fetch |

**Side effects:** Writes feeds and items to the database. Marks items no
longer in the live feed as archived. May delete feed rows when
`--remove-missing` is used. If `--with-unfurl` is set, also writes
`url_metadata`. Before fetching OPML lists, including directory mode, copies
each outline's `userAgent`, `type`, and `selector` values into the feed row;
missing values restore the defaults. Conflicting values for one URL stop the
fetch.

#### HTML scrape feeds

An OPML outline can treat an HTML page as a feed:

```xml
<outline type="scrape"
         xmlUrl="https://example.com/archive"
         selector="article.post" />
```

The normal HTTP path still handles User-Agent overrides, ETag, Last-Modified,
timeouts, and `--force`. After a 200 response, feedspool applies the selector,
uses a matched or nearby `<a>` element, resolves relative links, deduplicates
them, and stores feed-shaped items. Link text is the preferred title, followed
by the link's `title` attribute and the matched element's text.

Scrape is a first-class parser type, not a fallback when RSS parsing fails.
Scraped items have no `published_date`; feedspool uses `first_seen` for time
filters and ordering. Text feed lists remain URL-only RSS lists.

**JSON output (`--json`):**

```json
{
  "mode": "single|file|database",
  "totalFeeds": 12,
  "successful": 10,
  "errors": 1,
  "cached": 1,
  "totalItems": 250,
  "removedFeeds": 0
}
```

### show

List items for a single feed. The selector may be an exact URL or a unique URL
substring. Ambiguous selectors fail and list their matches.

**Usage:** `feedspool show <feed> [flags]`

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--format` | `table` | `table`, `json`, or `csv` |
| `--sort` | `newest` | `newest` or `oldest` |
| `--limit` | `0` | Max items (0 = all) |
| `--since` | (none) | Filter items after this RFC3339 timestamp |
| `--until` | (none) | Filter items before this RFC3339 timestamp |

**JSON shape:**

```json
{
  "url": "https://example.com/feed.xml",
  "title": "Example Feed",
  "description": "...",
  "Items": [
    {
      "id": 1,
      "feed_url": "https://example.com/feed.xml",
      "guid": "...",
      "title": "...",
      "link": "https://example.com/article",
      "published_date": "2026-05-01T12:00:00Z",
      "first_seen": "2026-05-01T12:05:00Z",
      "content": "...",
      "summary": "...",
      "archived": false
    }
  ]
}
```

**Side effects:** Read-only.

Database-reading commands automatically apply pending schema migrations when
opening an older database. “Read-only” here means they do not otherwise change
feeds, items, annotations, or metadata.

### feeds

List every tracked feed with its title, last fetch time, item count, and
consecutive fetch error count.

**Usage:** `feedspool feeds [flags]`

| Flag | Default | Description |
|---|---|---|
| `--format` | `table` | `table` or `json` |
| `--errors` | false | Show only feeds with a nonzero error count |

The global `--json` flag selects JSON when `--format` is left at its default.
JSON objects use `url`, `title`, `last_fetch_time`, `item_count`, and
`error_count` fields.

**Side effects:** Read-only.

### items

List items across all feeds, or narrow them by source, title, time, or
seen/unseen annotation. The optional positional URL remains an exact-match
shortcut; `--feed` instead performs a case-insensitive URL substring match.

**Usage:** `feedspool items [exact-feed-url] [flags]`

| Flag | Default | Description |
|---|---|---|
| `--feed` | (none) | Filter by feed URL substring |
| `--search` | (none) | Full-text search over title, summary, and body |
| `--since` | (none) | Items first discovered after this RFC3339 timestamp |
| `--until` | (none) | Items first discovered at or before this RFC3339 timestamp |
| `--limit` | `0` | Maximum results (0 = all) |
| `--sort` | `newest` | `newest`, `oldest`, or `relevance` (requires `--search`) |
| `--seen` | false | Only items carrying a `seen` annotation |
| `--unseen` | false | Only items without a `seen` annotation |
| `--mark-seen` | false | Add a `seen` annotation to returned items |
| `--format` | `table` | `table`, `json`, or `csv` |
| `--compact` | false | Emit compact JSON manifest fields only |

An exact positional URL cannot be combined with `--feed`; `--seen` and
`--unseen` are also mutually exclusive. The global `--json` flag selects JSON
when `--format` is left at its default. `--compact` requires JSON and emits
`feed_url`, `guid`, `title`, `link`, `published_date`, and `discovered_at`.
Discovery filters use `first_seen`,
falling back to publication time only for legacy rows without that field; this
makes `--since` suitable for a caller-owned last-checked cursor even when a
newly discovered post has an older publication date. Combined filters form the
half-open cursor window `(since, until]`, so a saved `until` value can become
the next run's `since` without repeating boundary items.

**`--search` is a full-text search over an item's title, summary, and body,**
indexed and ranked with SQLite's FTS5 rather than scanned as a substring. It
was a title-only substring match early in this tool's life, but that never
shipped in a tagged release — the `items` command itself postdates `v1.0.2` —
so there is no released contract to preserve. It takes a small query language,
spelled identically here and for the API's `?q=` below so the two surfaces
never disagree about what a search matches:

| Input | Meaning |
| --- | --- |
| `rust release` | both terms (implicit AND) |
| `"release notes"` | phrase |
| `-draft` | exclude |
| `secur*` | prefix |

Everything else is matched as literal text, so `C++`, `title:foo`, and `NEAR`
are searched for rather than treated as operators. A query of nothing but
exclusions (`-draft` on its own) exits nonzero — FTS5 cannot answer "everything
except X", and returning zero rows would read as a bug rather than a rejected
query.

`--sort relevance` ranks results by `bm25()` — title weighted above summary
above body — instead of discovery order, and requires `--search`. **`newest`
stays the default sort even when `--search` is given**; a search does not by
itself imply you want relevance order over the usual newest-first feed.

```bash
feedspool --json items --since 2026-08-25T12:00:00Z
feedspool --json items --compact --since 2026-08-25T12:00:00Z
feedspool items --feed example.com --search "release notes" --limit 20
feedspool items --search "container networking" --sort relevance --limit 20
```

**Side effects:** Read-only unless `--mark-seen` is set.

### item

Show one item selected by link or exact feed URL and GUID. Output includes the
stored item, annotations, and any unfurl metadata (OpenGraph/Twitter data,
image, and favicon) already present in the database. If multiple items share a
link, the command exits nonzero and lists each matching feed URL and GUID.

**Usage:** `feedspool item [link] [flags]`

| Flag | Default | Description |
|---|---|---|
| `--format` | `table` | `table` or `json` |
| `--feed` | (none) | Exact feed URL; requires `--guid` |
| `--guid` | (none) | Exact item GUID; requires `--feed` |

The global `--json` flag selects JSON when `--format` is left at its default.
The command does not fetch missing unfurl data; run `unfurl <link>` first when
needed.

**Side effects:** Read-only.

### status

Print a one-shot orientation summary: feed count, item count, newest fetch
attempt, number of failing feeds, and the sum of their consecutive errors.

**Usage:** `feedspool status`

Use global `--json` for the fields `feed_count`, `item_count`,
`last_fetch_time`, `failing_feed_count`, and `consecutive_error_count`. The
timestamp is `null` when no feed has been fetched.

**Side effects:** Read-only.

### unfurl

Extract OpenGraph, Twitter Card, and favicon metadata from URLs.

**Usage:** `feedspool unfurl [url] [flags]`

**Modes:**

- **Single URL:** `feedspool unfurl https://example.com/article`
- **Batch:** `feedspool unfurl` — processes item URLs in the database that
  do not yet have metadata (or whose previous fetch failed and is eligible
  for retry).

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--limit` | `0` | Max URLs to process in batch mode (0 = no limit) |
| `--format` | (none) | Single-URL mode: `json` for structured output |
| `--concurrency` | `32` | Max concurrent fetches |
| `--retry-after` | `1h` | Retry previously failed URLs after this duration |
| `--retry-immediate` | false | Retry all failed URLs now, ignoring `--retry-after` |
| `--skip-robots` | false | Bypass robots.txt checks |

**Side effects:** Writes to `url_metadata`. Network requests to target URLs
and to their `robots.txt` (unless `--skip-robots`).

**JSON shape (single URL with `--format json`):**

```json
{
  "url": "https://example.com/article",
  "title": "...",
  "description": "...",
  "image_url": "https://example.com/og.jpg",
  "favicon_url": "https://example.com/favicon.ico",
  "metadata": { /* additional fields */ },
  "last_fetch_at": "2026-05-09T12:00:00Z",
  "fetch_status_code": 200,
  "fetch_error": null,
  "created_at": "2026-05-09T11:00:00Z",
  "updated_at": "2026-05-09T12:00:00Z"
}
```

### render

Generate a static HTML site from the database.

**Usage:** `feedspool render [feed-url...] [flags]`

If feed URLs are provided positionally, only those are rendered; otherwise
all feeds in the database (or in the subscription file, with `--feeds`) are
included.

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--max-age` | (config: `24h`) | Time window for items, e.g. `24h`, `7d` |
| `--start` | (none) | RFC3339 start of explicit time range |
| `--end` | (none) | RFC3339 end of explicit time range |
| `--min-items-per-feed` | (config: `5`) | Floor on items per feed; `0` for none |
| `--max-items-per-feed` | (config: `50`) | Ceiling on items per feed; `0` for none |
| `--feeds-per-page` | (config: `25`) | Pagination size; `0` disables pagination |
| `--output` | `./build` | Output directory |
| `--templates` | (embedded) | Custom templates directory |
| `--assets` | (embedded) | Custom assets directory |
| `--feeds` | (none) | Subscription file to filter feeds by |
| `--format` | `text` | Subscription file format when `--feeds` is set |
| `--clean` | false | Wipe output directory before render |
| `--feeds-dir` | (config: `feedlist.dir`) | Directory mode; see [Multi-Site Directory Mode](#multi-site-directory-mode) |
| `--topic-growth-margin` | (config: `topics.growth_margin`, `2`) | Items a topic must gain or lose in 24h to show as growing or fading on the topics page |

`--max-age` and `--start`/`--end` are mutually exclusive. Custom template
and asset directories must already exist; the parent of `--output` must
exist. `--feeds-dir` cannot be combined with `--feeds`.

**Side effects:** Writes HTML, copies assets. Read-only on the database. In
directory mode, also writes the prune manifest (see
[Multi-Site Directory Mode](#multi-site-directory-mode)).

**Topics page.** When a topic run exists, `render` also writes `topics.html`
from the most recent run. Topics are grouped by trend status — new, growing,
fading, steady, then quiet — using the definitions under
[`topics latest`](#topics-latest), and sorted within each group by items in
the last 24 hours. Each topic shows its status, the number of feeds carrying
it, items today and the change against the previous day, items added since the
last run, and a sparkline of items per day. On per-site pages in directory
mode, every number counts only that site's feeds. Topics are anchored as
`topics.html#thread-N`, which stays valid across rebuilds for as long as the
topic's thread survives. A custom `--templates` directory keeps its older
`topics.html` until re-extracted; it still renders, without the trend markup.

### build

Fetch feeds and then render the site, in that order. A thin cron
convenience that reuses the `fetch` and `render` implementations — it is not
a third code path.

**Usage:** `feedspool build [flags]`

Works in both single-list and directory mode:

- **Single list mode:** `feedspool build` — uses `feedlist.filename` /
  `feedlist.format` from config, same as running `fetch` then `render` with
  no flags.
- **Directory mode:** `feedspool build --feeds-dir ./opml` — deduped union
  fetch, then one site per feed list plus an index. See
  [Multi-Site Directory Mode](#multi-site-directory-mode).

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--feeds-dir` | (config: `feedlist.dir`) | Directory of OPML/text feed lists |
| `--output` | `./build` | Output directory |
| `--clean` | false | Remove output directory before building |
| `--with-unfurl` | false | Run unfurl operations in parallel with feed fetching |

`build` deliberately exposes only these four flags. `fetch --max-age` means
"skip feeds fetched recently" and `render --max-age` means "the display time
window" — the same flag name with opposite meanings. Rather than invent
`--fetch-max-age`/`--render-max-age`, `build` defers all other tuning to
`feedspool.yaml` and leaves finer control to running `fetch` and `render`
directly.

**Side effects:** Same as `fetch` followed by `render`. If fetch reports a
partial failure (some feed lists skipped), `build` logs a warning and still
runs render, so a bad list never blocks the rest of the sites from
publishing.

### serve

Run a development HTTP server over the rendered site.

**Usage:** `feedspool serve [flags]`

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--port` | `8889` | TCP port to listen on |
| `--bind` | `""` | Address to listen on; `""` is all interfaces, `127.0.0.1` is this machine only |
| `--dir` | `./build` | Directory to serve |
| `--api` | false | Mount the JSON API at `/api/v1/` |

`PORT` env var overrides the config-file value but not an explicit `--port`
flag. Graceful shutdown on `SIGINT`/`SIGTERM` with a 5-second timeout.

With `--api`, the JSON API is served alongside the static files on the same
port. If the directory in `--dir` does not exist, `serve --api` runs API-only
rather than failing; without `--api` a missing directory is still an error.

There is deliberately no `--api-token` flag — a token passed on the command
line shows up in `ps` output. Set `serve.api.token` in the config file or the
`FEEDSPOOL_API_TOKEN` environment variable.

See [HTTP API](#http-api) for the endpoints.

This is intended for development — front it with a real web server in
production.

### purge

Two distinct cleanup operations, controlled by which flags you pass.

**Usage:** `feedspool purge [flags]`

**1. Age-based item purge (always runs).** Deletes archived items older than
`--age`, while keeping at least `--min-items` per feed regardless of age.
Orphaned `url_metadata` rows are deleted afterward.

**2. Feed-list cleanup (optional).** When `--format` and `--filename` are
provided (or configured as defaults), feeds whose URL is not in the
subscription list are deleted. ON DELETE CASCADE removes their items.

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--age` | (config: `30d`) | Cutoff for archived-item deletion |
| `--min-items` | (config: `10`) | Per-feed floor; `0` for no floor |
| `--dry-run` | false | Report what would be deleted without modifying the DB |
| `--format` | (config) | Subscription file format for feed cleanup |
| `--filename` | (config) | Subscription file path for feed cleanup |
| `--no-vacuum` | false | Skip post-purge `VACUUM` |

**Side effects:** Deletes from `items`, `feeds`, and `url_metadata`. Runs
`VACUUM` unless suppressed or in dry-run.

**JSON shape (age-based):**

```json
{
  "mode": "age",
  "dryRun": false,
  "cutoffDate": "2026-04-09T00:00:00Z",
  "minItemsKeep": 10,
  "deleted": 412,
  "metadataDeleted": 27
}
```

**JSON shape (feed-list cleanup):**

```json
{
  "mode": "feedlist",
  "dryRun": false,
  "filename": "feeds.opml",
  "format": "opml",
  "deleted": 3,
  "metadataDeleted": 5
}
```

### reindex

Bring the full-text search index (`item_text` and `items_fts`, see
[Data Model](#data-model)) up to date. Ordinary use needs no flags: fetching
already derives and indexes text for every item it writes, so this command
only fills in whatever is missing — freshly migrated rows, or items written
before the index existed.

**Usage:** `feedspool reindex [flags]`

| Flag | Default | Description |
|---|---|---|
| `--force` | false | Re-derive every item, not just the ones missing or stale text |

Use `--force` for either of two reasons:

- **After changing how text is derived or tokenized** — for example, if a
  future release changes the `porter` stemmer setting — since the stale rows
  otherwise look up to date and nothing else will invalidate them.
- **After running an older `feedspool` against the database.** A release
  rollback breaks the assumption the staleness check rests on: an older
  binary's item writes update `items.title` and `items.content` without
  touching `item_text`, and because the check ignores the source hash, the
  derived row goes on looking current forever. Items the old binary *inserted*
  are picked up by a plain `reindex` — they have no derived row at all — but
  items it *updated* are only repaired by `--force`.

`--force` rewrites rows in place rather than clearing them first, in the same
committed batches as any other backfill, so search keeps answering for the
whole run — each item goes from stale to fresh inside one transaction, and
there is no point at which the index is empty. An interruption leaves the rows
already rebuilt in their rebuilt state; re-running starts over from the
beginning rather than resuming, which costs a repeat of the work done so far
but never correctness.

Budget on the order of 30 seconds for a full rebuild on a 20,000-item spool
(measured at 34.4s). A no-op run — nothing to do — is still slower than it looks: about
5 seconds wall time on the same spool, nearly all of it spent scanning for
stale rows rather than doing any work.

Progress prints to stdout rather than the log, because a rebuild of a large
spool can run for tens of seconds and the default log level would otherwise
make it indistinguishable from a hang.

**Side effects:** Writes `item_text`; `--force` rewrites every row rather than
only the stale ones.

### embed

Compute vector embeddings for items in a time window, so they can be compared
by meaning rather than by shared words. Stored in `item_embeddings` (see
[Data Model](#data-model)) and read by [`related`](#related).

**Usage:** `feedspool embed [flags]`

| Flag | Default | Description |
|---|---|---|
| `--last` | `24h` | Embed items from this far back (`24h`, `2d`, `1w`) |
| `--since` | — | Embed items with an effective date at or after this time (RFC3339) |
| `--until` | now | Embed items with an effective date at or before this time (RFC3339) |
| `--model` | `embed.model` | Model to embed with |
| `--force` | false | Re-embed every item in the window, not just missing or stale ones |
| `--dry-run` | false | Report the work and exit without calling the provider |
| `--batch-size` | per model | Items per provider request |

`--last` cannot be combined with `--since`/`--until`; the command exits
non-zero rather than silently ignoring one. The flag is called `--last` and
not `--max-age` because `--max-age` already means two different things in this
tool — see [`fetch`](#fetch) and [`render`](#render).

Items are selected by **effective date** — published date, falling back to
`first_seen` — the same basis [`items --since/--until`](#items) uses.

Embeddings derive from the same stripped text the search index uses, so an item
with no `item_text` row cannot be embedded. The command counts those and points
at [`reindex`](#reindex). An item is re-embedded when its text changes or when
feedspool's embedding code changes; otherwise a second run has nothing to do.

Vectors are stored per model, so two models can be compared over the same items
without re-embedding between runs:

```bash
feedspool embed --last 2d                              # the configured default
feedspool embed --last 2d --model qwen3-embedding:0.6b # alongside, not instead
feedspool related <link> --model qwen3-embedding:0.6b   # compare by eye
```

This makes network calls to the configured provider, so it is deliberately
separate from `fetch` rather than folded into it. An interrupted run resumes
where it stopped: every batch is committed as it completes. Network calls
happen with no database transaction open, so a long run does not block a
concurrent `serve`.

**Provider configuration** lives under `embed:` — see the
[configuration reference](#full-configuration-reference).

The provider speaks **Ollama's `/api/embed`** wire format: it posts
`{model, input, options}` and reads back an `embeddings` array. Any endpoint
implementing that shape works by pointing `base_url` at it, with `api_key` sent
as a bearer token if the endpoint needs one. **OpenAI's embeddings API is a
different shape** (`/v1/embeddings`, returning `data[].embedding`) and is *not*
supported — pointing `base_url` at it will fail with a 404 or a decode error.
Supporting it would mean a second wire format, which is not implemented.

There is deliberately **no `--api-key` flag**: a token on the command line
lands in `ps` output. Use the config file or `FEEDSPOOL_EMBED_API_KEY`.

`num_ctx` is sent explicitly, because Ollama's own default is lower than the
models support and would silently truncate the longest items. Each model also
has an input cap derived from its context window, applied before sending:
relying on a provider's over-length behavior is not safe, as
`qwen3-embedding:0.6b` demonstrates by failing outright above ~2048 tokens of
configured context.

**Side effects:** Writes `item_embeddings`; makes network requests.

### related

Rank items by how close their embeddings are to one item's.

**Usage:** `feedspool related [link] [flags]`

| Flag | Default | Description |
|---|---|---|
| `--limit` | 10 | Maximum neighbors to return |
| `--model` | `embed.model` | Model to compare with |
| `--format` | table | Output format (`table`, `json`) |
| `--feed` | — | Select the subject by exact feed URL (requires `--guid`) |
| `--guid` | — | Select the subject by exact item GUID (requires `--feed`) |

The subject is selected by link, exactly as [`item`](#item) selects one. A link
matching more than one item exits non-zero listing each candidate; use `--feed`
and `--guid` together to pick one. Real feeds do reuse URLs across GUIDs, so
this is not a rare case.

Only items embedded **with the same model** are candidates, so run
[`embed`](#embed) over the window you care about first. A subject with no
embedding for the model exits non-zero saying so.

Similarity is cosine similarity, from 1.0 (identical direction) through 0
(unrelated) to −1.0 (opposed). **Read it relatively, not absolutely.** Models
differ in scale and none of them put unrelated text near zero: on a reference
corpus, `nomic-embed-text` scored a median of 0.59 between *unrelated* items,
with genuine relatedness living above roughly 0.75, while
`qwen3-embedding:0.6b` put the same genuine matches near 0.65 and unrelated
ones near 0.35. Compare a subject's neighbors against each other rather than
against a fixed threshold.

**Side effects:** None; read-only.

### export

Write all feeds currently in the database to a subscription file.

**Usage:** `feedspool export <filename> --format <opml|text>`

OPML exports include each feed's `userAgent`, `type`, and `selector`
configuration. Text lists contain URLs only, so exporting a scrape feed as text
does not preserve its parser configuration.

**Side effects:** Overwrites the target file.

### version

Print version metadata.

**Usage:** `feedspool version` (or `feedspool --version`)

**Text output:**

```
feedspool version v1.2.3
  commit: abc1234
  built:  2026-05-09T12:00:00Z
```

**JSON output (`--json`):**

```json
{ "version": "v1.2.3", "commit": "abc1234", "date": "2026-05-09T12:00:00Z" }
```

### topics

Cluster embedded items in a time window into trending topics, using LLM-generated descriptive labels.

**Usage:** `feedspool topics [flags]`

`topics` reads previously computed vector embeddings for a given window, calculates their cosine similarities, and clusters them using single-linkage agglomerative clustering. Clusters that meet the minimum item count are sent to a configured LLM provider to receive a concise topic label based on their headlines and text snippets.

The generated topics, along with their labels and item associations, are persisted as point-in-time artifacts in the database (`topic_runs`, `topics`, `topic_items`), and printed to standard output or as JSON.

**Threads and label inheritance.** Each topic is matched against the topics of the previous `lineage_lookback` runs by item-set overlap: an identical set of items (same `set_hash`) is the same thread; otherwise the best Jaccard overlap at or above `lineage_threshold` attaches the cluster to that thread; otherwise a new thread opens. A cluster whose overlap is at or above `inherit_threshold` keeps the thread's existing label and skips the LLM, which on a 7-day window run hourly is about 96% of topics. Threads live in `topic_threads` and each topic's thread, hash and label provenance in `topic_lineage`. Each run logs `Labeled N topics: X inherited, Y generated, Z new threads`.

**Flags:**
- `--last <duration>`: Cluster items from this far back (e.g., `24h`, `2d`, `1w`). Defaults to `1d`. Mutually exclusive with `--since`.
- `--since <rfc3339>`: Cluster items at or after this date.
- `--until <rfc3339>`: Cluster items at or before this date.
- `--model <string>`: Which embedding model to read from the database (defaults to `embed.model` in configuration).
- `--llm-model <string>`: Which LLM model to request for labeling (defaults to `topics.model` in configuration).
- `--threshold <float>`: Cosine similarity cutoff for clustering (defaults to `0.70`). A tighter threshold (like `0.80`) will break up large generic blobs into highly specific story clusters.
- `--min-items <int>`: Minimum items required to keep and label a cluster (defaults to `5`). Smaller clusters are discarded.
- `--concurrency <int>`: How many simultaneous labeling requests to make to the LLM provider (defaults to `topics.concurrency` in config).
- `--no-inherit`: Label every cluster fresh instead of reusing the label of an unchanged topic. Threads are still assigned. Use after switching `topics.model` to relabel everything once.
- `--json`: Output the generated topics in JSON format. Each entry carries `label`, `score`, `count`, `thread_id`, `set_hash`, `label_source` (`generated` or `inherited`) and `transition` (`new` or `survived`), plus a `trend` object (see [`topics latest`](#topics-latest)).

**Configuration:**
Requires a `[topics]` block in `feedspool.yaml` with the LLM API's base URL and model name (an API key is optional). `topics` transparently supports both Ollama and OpenAI-compatible API schemas (like LiteLLM or vLLM). It detects OpenAI-compatible schemas automatically if the base URL contains `/v1` or `openai`.

```yaml
embed:
  base_url: "http://localhost:11434"
  model: "nomic-embed-text"

topics:
  # Examples: Ollama (http://localhost:11434) or OpenAI-compatible (http://127.0.0.1:4000/v1)
  base_url: "http://192.168.0.199:4000/v1"
  model: "gemini-2.5-flash"
  api_key: "sk-..." 
  concurrency: 5
  lineage_lookback: 6      # previous runs searched for the same topic
  lineage_threshold: 0.5   # Jaccard at/above which a cluster joins an existing thread
  inherit_threshold: 0.9   # Jaccard at/above which it keeps the thread's label
  growth_margin: 2         # items gained/lost in 24h to show as growing/fading
  prompt_file: ""          # optional host-side template; {{items}} is replaced
  sample_items: 5          # titles/snippets sent to the labeler
  label_policy_file: ""    # optional YAML policy; empty uses the embedded default
  label_guard: false       # apply the policy after generation
  generic_label: "Software Development"
```

The default prompt is the Go-embedded `internal/topics/prompt.md`; `prompt_file` lets an operator
edit the template on the host without rebuilding. The labeler sees `sample_items` items, each as
`Title: ...` plus the first 500 characters of the item body.

#### Labeling and the label policy

A topic label comes from the model. The prompt and the sample decide what the model sees; the label
policy is a deterministic safety net for known, repeatable over-specific labels. It runs only when
`label_guard: true`, and only for a freshly generated label. Labels inherited from an earlier thread
skip the labeler and the policy; singleton clusters use the item title and skip both. Run
`topics --no-inherit` when a prompt, sample, or policy change must affect existing threads.

The controls, in order:

1. **Prompt** (`prompt_file` or the embedded `internal/topics/prompt.md`): instructs the model.
2. **Sample** (`sample_items`, default 5): the first items in the cluster, each as `Title: ...`
   plus up to 500 characters of body. It is not a random sample of the whole cluster.
3. **Policy** (`label_policy_file` or embedded `internal/topics/label_policy.yaml`): after the
   model answers, it checks the label for a known term and counts that term in the sampled text.
4. **Inheritance**: a cluster whose item set matches an existing thread at or above
   `inherit_threshold` reuses the thread label; the policy is not consulted.

The policy is a list of rules. The default policy has one language rule:

```yaml
rules:
  - name: programming-language
    terms: [rust, golang, go, python]
    match: word        # word (default) or substring
    require: all       # all (default) or majority
    action: generalize # the only action today
    replacement: Software Development
```

Add categories as data, not code:

```yaml
rules:
  - name: vendor
    terms: [Anthropic, OpenAI]
    match: word
    require: all
    action: generalize
    replacement: AI Industry
```

Evaluation semantics:

- The label is searched for each term, case-insensitively. `word` splits on non-alphanumerics
  except `+` and `#`; use `substring` for multi-word or hyphenated terms.
- The first matching rule and term wins. Rule order is priority; put specific rules before broad
  ones.
- Support is the number of sampled snippets containing the term; `Total` is the number of sampled
  snippets. The snippets include bodies, not just titles. `all` requires every snippet; `majority`
  requires `floor(n/2)+1`. An empty sample is unsupported.
- Supported: keep the label. Unsupported: use the rule's `replacement`; if empty, `generic_label`;
  if that is empty, `Software Development`.
- Only `generalize` is implemented. Unknown `match`, `require`, or `action` values make the
  `topics` run fail before it opens the database.
- The default policy is embedded. Set `label_policy_file` to an absolute path to override it; the
  file is read on every `topics` run. A malformed override fails the run even when
  `label_guard: false`; remove the path or fix it.

When a rule fires, the topics log includes the rule, term, support, and replacement:

```
level=info msg="Label policy rule \"programming-language\" matched term \"rust\" (support 2/5): \"Rust Programming\" -> \"Software Development\""
```

A matched rule that keeps the label logs at debug level, so at the default info level a kept match is
silent. No info-level hit means no rule generalized the label; it does not mean the policy is
disabled.

**Choosing the lever:**

| Symptom | First lever |
| --- | --- |
| A label names a minority term | Add a policy rule |
| Many labels are consistently too specific | Prompt or sample size |
| The label flips between runs | Prompt/model; not policy |
| A stale thread label | `topics --no-inherit` |
| Non-English label | Prompt/model/provider |
| Case, punctuation, or length | Prompt or code |

Add a rule only after the same category is wrong more than once. Prefer `require: all` for
language labels; use `majority` only when partial support is acceptable. `go`, `swift`, `rust`, and
`java` are ordinary words, and support counts bodies, so a lowercase “go” can support “Go
Programming”; the policy cannot fix an unrepresentative sample.

**Operating the policy:**

1. Inspect the topic run and the sample before changing anything. `topics --json` shows labels,
   provenance, and counts; the `topic_runs`, `topics`, and `topic_items` tables retain the run.
2. Fix the prompt or sample first when the problem is broad or random.
3. For a repeatable category, add a rule to the host policy file, set `label_guard: true`, and keep
   the file path absolute.
4. Validate the policy and tests with `go test ./internal/topics` (or `make check`). A malformed
   policy fails the `topics` run.
5. Trial the change on a database copy. `topics --no-inherit` relabels every cluster and writes a
   new run; it is the only way to apply a new policy to existing thread labels.
6. Record the policy change and the relabel run in the operational notes.

**Limits:** the policy sees only the sample, cannot judge the full cluster, and only checks terms
present in the label. It does not call the model again, and it does not repair non-English output,
structural formatting, or a biased sample. Keep the engine generic; add vocabularies and
replacements as data.

**Side effects:** Writes `topic_runs`, `topics`, `topic_items`, `topic_threads`, and `topic_lineage`; makes network requests to the `topics` LLM provider for clusters that do not inherit a label.

#### topics latest

Show the most recent topic run with trend signals for each topic.

**Usage:** `feedspool topics latest [--growth-margin N] [--json]`

- `--growth-margin <int>`: items a topic must gain or lose in the last 24h,
  against the 24h before, to show as growing or fading. Defaults to
  `topics.growth_margin` (2). Handy for trying values before changing config.

Read-only: no clustering, no LLM calls, no new topic run. Trends are computed
from the stored run, its threads (see `topic_threads` under Data Model), and
item dates.

```
STATUS   ITEMS  FEEDS  24H  PREV24H  +NEW  -GONE  DAILY    LABEL
new      16     7      16   0        2     0      ▁▁▁▁▁▁█  Xbox layoffs, studio consolidation
fading   40     5      4    11       0     0      ▁▁▁█▁▄▂  Trump bans media from White House
growing  7      5      2    0        0     0      ▁▁▁█▂▁▄  Human Brain Two Organs
```

Every signal is anchored on the run's window end, not on the current time,
so an old run always reports the same thing:

- **DAILY** (`daily`): item counts in consecutive 24-hour buckets ending at
  the window end, oldest first — seven buckets for a 7-day window. Buckets are
  closed on the right, so an item exactly 24h old counts in the earlier bucket.
  Items dated outside the window count in the nearest edge bucket, so the
  counts always sum to ITEMS. The table renders them as a sparkline scaled to
  the topic's own peak.
- **24H** / **PREV24H** (`last_24h`, `prior_24h`): the last two buckets.
- **FEEDS** (`distinct_feeds`): distinct feeds among the topic's items.
- **+NEW** / **-GONE** (`new_items`, `dropped_items`): members added and
  dropped since the same thread's topic in the most recent earlier run that
  had it — however long ago, regardless of `lineage_lookback`. A new thread
  reports all its items as new.
- **STATUS** (`status`), first match wins: `new` if the thread was first seen
  within 24h of the window end; `growing` if 24H exceeds PREV24H by at least
  the growth margin (`topics.growth_margin`, default 2); `fading` if it falls
  short by at least that margin; `quiet` if both are 0 (nothing
  in two days); otherwise `steady`. The margin keeps a topic from flipping
  between growing and fading as single items age across the 24h boundary on
  each hourly run. The change arrow on the rendered page is coloured by the
  status, so it never disagrees with the badge. With a window of 24h or less PREV24H is
  always 0.
- `thread_first_seen`: when the topic's thread first appeared (JSON only).

`--json` emits `{"run": {...}, "topics": [...]}`, each topic carrying `label`,
`score`, `count`, `thread_id`, `set_hash`, `label_source`, and `trend`. With no
topic runs yet it prints `null`.

## HTTP API

A read/write JSON API over the feed database, mounted at `/api/v1/` by
`feedspool serve --api`. It is off by default.

```bash
feedspool serve --api                        # API plus the static site
feedspool serve --api --bind 127.0.0.1       # reachable only from this machine
```

The machine-readable contract lives at `/api/v1/openapi.yaml`, served by the
binary itself. A test fails the build if it drifts from the routes.

### Authentication and exposure

Authentication is **off unless you configure a token**:

```yaml
serve:
  api:
    enabled: true
    token: ""     # empty means no auth
```

or `FEEDSPOOL_API_TOKEN=... feedspool serve --api`. There is no `--api-token`
flag on purpose — a token on the command line lands in `ps` output.

With a token set, every request needs `Authorization: Bearer <token>`, reads
included.

`serve` binds all interfaces by default. If the API is enabled, bound
off-loopback, and has no token, startup logs a warning: anyone who can reach
the port can read and annotate your feeds. Use `--bind 127.0.0.1`, set a token,
or front it with a reverse proxy.

### Endpoints

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/v1/` | API and build versions |
| `GET` | `/api/v1/openapi.yaml` | The contract |
| `GET` | `/api/v1/status` | Spool health, mirroring `feedspool status` |
| `GET` | `/api/v1/feeds` | List feeds |
| `GET` | `/api/v1/feeds/{feedID}` | One feed |
| `GET` | `/api/v1/items` | List items |
| `GET` | `/api/v1/items/{itemID}` | One item |
| `GET` | `/api/v1/items/{itemID}/annotations` | An item's annotations |
| `POST` | `/api/v1/items/{itemID}/annotations` | Add an annotation |
| `DELETE` | `/api/v1/items/{itemID}/annotations/{kind}` | Remove annotations |
| `POST` | `/api/v1/annotations` | Add one annotation to many items |

### Identifiers

IDs are derived from natural keys rather than stored, so they survive a
`purge`-then-refetch cycle that would reassign `items.id`:

- **Feed ID** — first 8 hex characters of `sha256(feed_url)`. The same value
  the renderer uses for `feeds/<id>.html`, so an API resource and its static
  page line up.
- **Item ID** — first 16 hex characters of `sha256(feed_url + "\n" + guid)`.

Every payload carries the underlying `feed_url` and `guid`, so nothing forces
you to reimplement the hash. To look something up by its natural key, filter
the collection: `?url=` on feeds, `?link=` on items.

### Reading items

```bash
curl -s 'localhost:8889/api/v1/items?limit=20&seen=false' | jq '.data[].title'
```

| Parameter | Values | Default |
|---|---|---|
| `feed_id` | 8-hex feed ID | — |
| `feed_url` | exact feed URL | — |
| `feed_query` | feed URL substring, case-insensitive | — |
| `link` | exact item link | — |
| `q` | full-text search over title, summary, and body; at most 2048 characters | — |
| `since` / `until` | RFC3339, on discovery time | — |
| `seen` | `true` \| `false` | both |
| `archived` | `true` \| `false` \| `any` | `false` |
| `sort` | `newest` \| `oldest` \| `relevance` (requires `q`) | `newest` |
| `limit` | 1–200 | 50 |
| `cursor` | opaque continuation token | — |
| `include` | `content`, `raw`, `metadata`, `annotations` | none |

`feed_id`, `feed_url`, and `feed_query` are mutually exclusive.

Three of these have sharp edges worth knowing:

- **`archived` defaults to `false`, which differs from `feedspool items`**,
  where archived rows are included. The API default means "my current feed."
  Pass `archived=any` to match the CLI.
- **`since` and `until` filter on discovery time**, not publication date —
  `first_seen`, falling back to `published_date`. This matches
  `feedspool items --since`, and it is what you want for polling: feeds
  routinely backdate `published_date`, so a publication-date filter silently
  misses backdated arrivals. The `discovered_at` field on every item is
  exactly this value, so `since = max(discovered_at)` is a correct way to ask
  "what is new since I last looked." **`since` is exclusive and `until` is
  inclusive**, matching `feedspool items`, which is what makes that polling
  pattern return only new items rather than the whole boundary batch again
  every time. Note that items are *ordered* by the opposite precedence
  (`published_date` falling back to `first_seen`), so `discovered_at` is a
  polling key, not a sort key.
- **`q` is a full-text search over an item's title, summary, and body,**
  indexed and ranked with SQLite's FTS5, spelled identically to
  `feedspool items --search` so the two surfaces never disagree about what a
  search matches. This endpoint has never shipped in a tagged release — it
  merged after `v1.0.2` and exists only in the `latest` dev prerelease — so
  there was never a released substring contract to preserve; what you see here
  is what `q` has always meant. It accepts a small query language:

  | Input | Meaning |
  | --- | --- |
  | `rust release` | both terms (implicit AND) |
  | `"release notes"` | phrase |
  | `-draft` | exclude |
  | `secur*` | prefix |

  Everything else is matched as literal text, so `C++`, `title:foo`, and
  `NEAR` are searched for rather than treated as operators. A query of nothing
  but exclusions (`q=-draft` on its own) is a `400 invalid_parameter` — FTS5
  cannot answer "everything except X", and an empty result set would read as a
  bug rather than a rejected query. **`q` is limited to 2048 characters**, also
  a `400 invalid_parameter` past that: no search box comes near the cap, but
  without one a single request can carry a chain of hundreds of thousands of
  terms and hold the one database connection for as long as it takes to run. `sort=relevance` ranks by `bm25()` (title
  weighted above summary above body) and requires `q`; **`newest` stays the
  default sort even when `q` is given.** Remember that `archived` defaults to
  `false` here — a search against this endpoint sees fewer hits than the same
  search on `feedspool items` unless you also pass `archived=any`.

**Unknown parameters are rejected with a 400** rather than ignored, so
`?limitt=10` tells you about the typo instead of quietly returning the default
page.

### The `include` parameter

Heavy fields are opt-in, because a 50-item page carrying full article HTML runs
to megabytes:

| Value | Adds | Where |
|---|---|---|
| `content` | the full item body | items |
| `raw` | the raw parsed source blob | items, feeds |
| `metadata` | the unfurl record for the item's link | items |
| `annotations` | the item's annotations | items |
| `counts` | `item_count`, `unseen_count` | feeds |

`GET /api/v1/items/{id}` defaults to `content,annotations`; passing `include`
replaces that default rather than adding to it. Everything else defaults to
none.

### Pagination

Collections are keyset-paginated, not offset-paginated. Items arrive at the
head of the ordering continuously, and offsets would skip and duplicate rows
mid-scan.

```json
{ "data": [ ... ], "next_cursor": "eyJ2IjoxLCJyIjow...", "limit": 50 }
```

`next_cursor` is `null` when the result set is exhausted. Treat it as opaque —
its encoding is explicitly outside the compatibility promise.

There is no `total`: it costs a second full scan and is stale by the time you
read it.

Paging through everything:

```bash
cursor=""
while :; do
  page=$(curl -s "localhost:8889/api/v1/items?limit=100${cursor:+&cursor=$cursor}")
  echo "$page" | jq -r '.data[].link'
  cursor=$(echo "$page" | jq -r '.next_cursor // empty')
  [ -n "$cursor" ] || break
done
```

### Annotations

```bash
# Mark one item seen. 201 if created, 200 if it was already there.
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"kind":"seen"}' \
  localhost:8889/api/v1/items/9f2c4a1be7d03518/annotations

# Mark a whole page seen in one call.
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"item_ids":["9f2c...","1a4b..."],"kind":"seen"}' \
  localhost:8889/api/v1/annotations
# → {"added":12,"already_present":3,"not_found":[]}

# Unmark. 204 whether or not anything matched.
curl -s -X DELETE localhost:8889/api/v1/items/9f2c4a1be7d03518/annotations/seen
```

Adding is idempotent — the same annotation twice writes one row.

`DELETE` mirrors the CLI exactly: with no `?value=`, it removes rows whose
value is NULL; with `?value=x`, only rows matching `x`. It does not remove
every row of a kind regardless of value.

Bulk is **add only**. Marking a screenful seen is the common operation;
unmarking a screenful is not. Unknown item IDs land in `not_found` rather than
failing the whole request. Cap is 500 IDs per call.

**Annotation kinds written through the API must match
`^[A-Za-z0-9_.:-]{1,64}$`.** `{kind}` is a path segment in the `DELETE` route,
and a kind containing a slash is not reliably addressable. The CLI is not
restricted, so a kind created by `feedspool annotate` outside that set is
readable through the API but has to be removed with `feedspool unannotate`.

### Errors

```json
{"error": {"code": "invalid_cursor", "message": "cursor is not valid base64url"}}
```

| Code | Status |
|---|---|
| `invalid_parameter` | 400 |
| `invalid_cursor` | 400 |
| `unauthorized` | 401 |
| `not_found` | 404 |
| `method_not_allowed` | 405 |
| `payload_too_large` | 413 |
| `unsupported_media_type` | 415 |
| `internal_error` | 500 |

`internal_error` messages are generic; the detail goes to the server log.

### Compatibility

The version lives in the path. Within `v1`, changes are **additive only**: new
fields, new optional parameters, new endpoints, new error codes, new `include`
values. Removing or renaming a field, changing a type, or changing a
parameter's default requires `v2`.

The cursor encoding is explicitly excluded — it may change within v1.

## Multi-Site Directory Mode

Point `fetch`, `render`, or `build` at a *directory* of feed lists instead of
a single file, and feedspool builds one site per feed list plus a top-level
index page linking them all — one deduped fetch pass across every list, one
render pass per site. Useful for topical collections ("newspapers" for tech,
news, comics) or curated public pages published as a directory of
independently-deployable sites.

### Output layout

```
build/
├── index.html               # site directory index
├── site-index.css
├── site-index.js
├── css/                     # site-index.css's @imports
│   ├── base.css
│   ├── site-index.css
│   └── variables.css
├── js/                      # site-index.js's imports
│   └── time-formatter.js
├── .feedspool-sites.json    # prune manifest
├── tech-blogs/
│   ├── index.html
│   ├── index.css
│   ├── index.js
│   └── feeds/…
├── comics/
│   └── …
└── scratch/
    └── …
```

Every site subdirectory is exactly what a single-list `render --output <dir>`
would produce, including its own copy of the CSS/JS bundle. Assets are
referenced with bare relative paths, so any one subdirectory can be deployed
on its own without the rest.

### Commands

```bash
feedspool fetch  --feeds-dir ./opml/    # discover -> union -> dedupe -> one fetch pass
feedspool render --feeds-dir ./opml/    # render each site -> prune -> render index
feedspool build  --feeds-dir ./opml/    # convenience: fetch then render
```

Config key: `feedlist.dir`. The flag is `--feeds-dir`, not `--dir`, because
`serve --dir` already means "the directory to serve."

`fetch --feeds-dir` prints the dedup win, unless `--json` is set (in which
case the line is suppressed so stdout stays machine-parseable), e.g.:

```
Found 2 feed lists, 1 unique feed (2 references)
```

`render --feeds-dir` prints a per-site summary and a closing pointer at the
index:

```
Generated 2 sites in ./build
  comics     2 feeds, 4 items
  tech-blogs 1 feed, 2 items
Open build/index.html in your browser to view the site
```

If a stale site directory is pruned, an extra line appears before the
closing pointer (`Pruned 1 stale site directory: comics`, or `Pruned N stale
site directories: a, b, c` for more than one). If a site failed to render,
it is listed with its error instead of counts, e.g. `comics failed to
render: ...`.

### What is scanned

Discovery is **non-recursive**: `os.ReadDir` on the given directory. Only
regular files with a `.opml` or `.txt` extension (case-insensitive) are
picked up; everything else — other file types, `README.md`, subdirectories —
is ignored silently.

### Naming

- **Slug** (the output subdirectory name): the filename base, lowercased,
  with runs of non-alphanumeric characters collapsed to a single `-` and
  leading/trailing `-` trimmed. `Tech Blogs.opml` -> `tech-blogs`.
- **Site title**: an OPML's `<head><title>`, falling back to the filename base
  if absent. Text lists carry no title, so they always use the filename base
  (`scratch.txt` -> title `scratch`). This is both the label on the top-level
  index and the `<title>` and `<h1>` of every page inside that site,
  including its per-feed pages, whose tab titles read `Feed Name - Site
  Title`.

Single-list mode derives the same title the same way, so `render --feeds
tech.opml` produces a site headed `Tech Blogs` rather than a generic one. A
render straight from the database has no feed list to take a name from and
falls back to `feedspool`. The top-level directory index is also headed
`feedspool`, since it spans every list rather than belonging to one.

**Limitation:** a filename whose base contains no ASCII letters or digits at
all (for example, one written entirely in non-Latin script) slugifies to an
empty string. This is a hard error naming the offending file rather than a
graceful fallback — rename the file to include at least one ASCII
alphanumeric character.

### Why `build` has so few flags

`build` exposes only `--feeds-dir`, `--output`, `--clean`, and
`--with-unfurl`; everything else comes from `feedspool.yaml`. This is
deliberate, not an oversight: `fetch --max-age` means "skip feeds fetched
within this duration" and `render --max-age` means "the display time
window" — the same flag name with opposite meanings. Rather than invent
`--fetch-max-age`/`--render-max-age`, `build` stays a thin cron convenience
and defers all tuning to config. Run `fetch` and `render` directly when you
need finer control than `build` offers.

`build` also works in single-list mode: with no `--feeds-dir` and no
`feedlist.dir` configured, it is an ordinary fetch-then-render using
`feedlist.filename`/`feedlist.format`.

### Mutual exclusion

- `--feeds-dir` together with `--filename`/`--format` (`fetch`) or `--feeds`
  (`render`) is a hard error.
- Config containing both `feedlist.dir` and `feedlist.filename` is an
  ambiguous-config error at load time.
- An explicit `--filename`/`--feeds` flag overrides a configured
  `feedlist.dir` — single-file mode wins when asked for directly.
- With neither `--feeds-dir` nor `feedlist.dir` set anywhere, every existing
  single-list code path behaves exactly as it always has.

### Pruning and the manifest

After each directory-mode render, feedspool writes
`<output>/.feedspool-sites.json`:

```json
{"version": 1, "slugs": ["comics", "news", "tech-blogs"]}
```

On the next render, any slug present in that manifest but no longer
discovered on disk has its output subdirectory removed — this is how a
deleted or renamed feed list's stale site directory disappears instead of
lingering forever. Pruning is scoped tightly for safety: a candidate is only
removed if it was named in the previous manifest, resolves to a direct child
of the output root (never the root itself, no path traversal), and is
actually a directory (symlinks are skipped). A missing, corrupt, or
unknown-version manifest degrades to "prune nothing" rather than failing the
run — the first run after `--clean` simply has nothing to prune.

A site is linked from the index only if `<output>/<slug>/index.html` exists
on disk after the render pass: a site that failed to render this run but
built successfully before stays linked, serving slightly stale content
rather than a dead link; a site that has never built successfully is
omitted from the index entirely.

`--clean` removes the entire output root once, up front — but only *after*
the feed-list directory has been validated, so a mistyped `--feeds-dir` path
can't wipe out a published site.

### Failure policy

One bad feed list must not sink a scheduled publish:

| Failure | Behavior | Exit |
|---|---|---|
| `--feeds-dir` missing or is a file | Hard error before any work | non-zero |
| No feed lists found in directory | Hard error naming the directory | non-zero |
| Slug collision between two files | Hard error naming both files | non-zero |
| One feed list fails to parse | Warn, skip that site, continue | non-zero |
| Individual feed fetch fails | Existing per-feed handling; never aborts | zero |
| One site fails to render | Warn, continue with remaining sites | non-zero |

The non-zero exit on partial failure matters for cron and CI: the site still
publishes, but the run is visibly not clean, so a monitoring job notices
even though nothing looks broken from the browser.

Feeds shared across feed lists are fetched exactly once — the fetch phase
unions and dedupes URLs across every discovered list before fetching.
`--remove-missing` in directory mode operates on that deduped union, not
per-file, since removing per-file would have each list delete the other
lists' feeds.

### Docker

The Docker image auto-detects a `feeds.d/` directory and configures this
mode automatically — see [Docker Reference](#docker-reference).

## Data Model

The database is plain SQLite. You can query it directly with `sqlite3
feeds.db` while feedspool is running (SQLite supports concurrent readers).

### `feeds`

One row per feed URL.

| Column | Type | Notes |
|---|---|---|
| `url` | TEXT PK | Feed URL |
| `title` | TEXT | Parsed feed title |
| `description` | TEXT | Parsed feed description |
| `last_updated` | DATETIME | From feed's UpdatedParsed/PublishedParsed |
| `etag` | TEXT | HTTP ETag for conditional GET |
| `last_modified` | TEXT | HTTP Last-Modified for conditional GET |
| `last_fetch_time` | DATETIME | Last fetch attempt (success or failure) |
| `last_successful_fetch` | DATETIME | Last 200 OK |
| `error_count` | INTEGER | Consecutive errors; reset on success |
| `user_agent` | TEXT | Optional per-feed request User-Agent |
| `type` | TEXT | `rss` (default) or `scrape` |
| `scrape_selector` | TEXT | CSS selector for a scrape feed |
| `last_error` | TEXT | Last error message |
| `latest_item_date` | DATETIME | Most recent clamped `published_date`, falling back to `first_seen` |
| `feed_json` | JSON | Full parsed feed structure |

### `items`

One row per (feed_url, guid). Items not present in the latest fetch are
flagged `archived=1` rather than deleted.

| Column | Type | Notes |
|---|---|---|
| `id` | INTEGER PK | Autoincrement |
| `feed_url` | TEXT | FK → `feeds.url`, ON DELETE CASCADE |
| `guid` | TEXT | Normalized GUID; see [GUID dedup](#guid-deduplication) |
| `title` | TEXT | |
| `link` | TEXT | Item URL |
| `published_date` | DATETIME | Nullable; *clamped* when present, otherwise `first_seen` is used |
| `content` | TEXT | Full content (HTML entities decoded) |
| `summary` | TEXT | Description/summary |
| `archived` | BOOLEAN | `1` once item disappears from the live feed |
| `item_json` | JSON | Full parsed item |
| `first_seen` | DATETIME | Wall-clock time we first inserted this item |

Indexes: `idx_items_feed_url`, `idx_items_published_date`,
`idx_items_archived`. UNIQUE constraint on `(feed_url, guid)`.

### `url_metadata`

Unfurl results, keyed by item link URL.

| Column | Type | Notes |
|---|---|---|
| `url` | TEXT PK | |
| `title`, `description`, `image_url`, `favicon_url` | TEXT | Extracted |
| `metadata` | JSON | Extra fields (Twitter Card, OpenGraph extras) |
| `last_fetch_at` | DATETIME | |
| `fetch_status_code` | INTEGER | Last HTTP status |
| `fetch_error` | TEXT | Last error, if any |
| `created_at` | DATETIME | |
| `updated_at` | DATETIME | Auto-updated by trigger |

A row with `fetch_status_code` in 2xx is considered final; failures may be
retried per `--retry-after`.

### `item_text`

HTML-stripped derived text for full-text search, one row per item. This is
the canonical text both search and (per #30) any future embedding work index
against, kept separate from `items` so the raw markup never leaks into search
results.

| Column | Type | Notes |
|---|---|---|
| `item_id` | INTEGER PK | FK → `items.id`, ON DELETE CASCADE |
| `title` | TEXT | Stripped title |
| `summary` | TEXT | Stripped summary |
| `body` | TEXT | Stripped content, truncated at 256 KiB as a bloat guard |
| `source_hash` | TEXT | Hash of the source columns this row was derived from |
| `generator` | TEXT | Name of the derivation logic that produced this row |
| `generator_version` | INTEGER | Bumped when derivation logic changes; drives staleness checks |
| `computed_at` | DATETIME | |

`feedspool fetch` keeps this table current as items are written.
`feedspool reindex` fills in anything missing (a fresh migration, or items
written before the index existed); `reindex --force` re-derives every row,
which is what a change to `generator_version` calls for.

### `items_fts`

An external-content FTS5 virtual table indexing `item_text`, maintained by
triggers on `item_text` rather than by application code — the triggers are
what make deletes through `ON DELETE CASCADE` (dropping a feed, purging items)
keep the index consistent without a code path that has to remember to update
it.

```sql
CREATE VIRTUAL TABLE items_fts USING fts5(
    title, summary, body,
    content='item_text', content_rowid='item_id',
    tokenize="porter unicode61 remove_diacritics 2"
);
```

`porter` stemming means a search for `network` also matches `networking` and
`networked`, and `secur*` and `security` both match `secure`. It costs a
little precision on an exact known-item lookup, in exchange for recall on
everything else — kept as the default. Search ranks matches with
`bm25(items_fts, 10.0, 4.0, 1.0)`, weighting a title hit above a summary hit
above a body hit.

Upgrading an existing database runs a one-time backfill (migration 11) that
derives text for every item already in the spool, alongside whatever earlier
migrations also need to run. On a 32,622-item production spool, migrating from
schema v4 to v11 took 33 seconds wall time end to end and grew the database
file by about 24%.

Any command can trigger that upgrade, because the check that a database is
usable is also what applies pending migrations — so the command that pays for
it is usually an incidental `status` or a cron `fetch` rather than something
you chose to run. Each migration announces itself first and the backfill
reports as it goes:

```
Migrating database to schema version 10: deduplicate annotations and enforce uniqueness...
Migrating database to schema version 11: derive item text and build the full-text search index...
  500 of 32622 items
  1000 of 32622 items
```

That output goes to **stderr**, not stdout, so it never contaminates
`--format json` piped into `jq`.

### `item_embeddings`

One row per (item, embedding model). Written only by [`embed`](#embed) — there
is no trigger and no live write path, unlike `item_text`.

```sql
CREATE TABLE item_embeddings (
    item_id           INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    model_id          TEXT    NOT NULL,   -- "nomic-embed-text"
    dims              INTEGER NOT NULL,   -- 768 | 1024, model-dependent
    vector            BLOB    NOT NULL,   -- float32 little-endian, dims*4 bytes
    source_hash       TEXT    NOT NULL,   -- copied from item_text.source_hash
    generator_version INTEGER NOT NULL,
    computed_at       DATETIME NOT NULL,
    PRIMARY KEY (item_id, model_id)
);
```

The primary key is **composite** for two reasons: comparing two models needs
both answers for the same item at once, and the models disagree on vector width
(768 for `nomic-embed-text`, 1024 for `qwen3-embedding`), so one fixed-width row
could not hold both. Embedding a second model adds rows rather than replacing
them; nothing prunes them automatically.

`source_hash` is copied from `item_text`, and comparing the two is how a
revised item is noticed. `item_text` can skip that comparison because a trigger
keeps it fresh; embeddings have no trigger, so without the hash a revised item
would keep a stale vector indefinitely.

Vectors are normalized by the model, which is why similarity is a plain dot
product with no magnitude stored. Storage runs about 3 KB per item per model at
768 dimensions — roughly 106 MB for a 34,600-item spool, or 248 MB with two
models fully backfilled.

Migration 12 creates this table and **does not backfill**, unlike migration 11.
Embedding needs network access and a configured provider, and migrations run on
any command that opens the database — a backfilling migration would turn a
`status` into a network operation. Run [`embed`](#embed) explicitly.

### `topic_threads` and `topic_lineage`

A thread is a topic's identity across runs; `topic_lineage` is one row per
topic saying which thread it belongs to, the hash of its item set, and where
its label came from. Written by [`topics`](#topics); read by the next run to
match clusters and reuse labels.

```sql
CREATE TABLE topic_threads (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    first_seen_at DATETIME NOT NULL,   -- run that opened the thread
    last_seen_at  DATETIME NOT NULL,   -- latest run with a topic in it
    label         TEXT     NOT NULL,   -- current label; what survivors inherit
    labeled_at    DATETIME NOT NULL    -- when the label was last generated
);
CREATE TABLE topic_lineage (
    topic_id     INTEGER PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
    thread_id    INTEGER NOT NULL REFERENCES topic_threads(id),
    set_hash     TEXT    NOT NULL,     -- sha256 prefix over sorted item IDs
    label_source TEXT    NOT NULL      -- generated | inherited
);
```

`topic_threads` has no foreign key to runs on purpose: a thread outlives the
runs that created it. [`purge`](#purge) removes a thread once no lineage row
points at it. Migration 14 creates both tables and **backfills** them over every
retained run — in-process, from rows already stored, no network — so the first
run after upgrading already inherits.

### `schema_migrations`

Internal version tracking. Current version: 14.

## SQL Recipes

Run these via `sqlite3 feeds.db "..."` or any SQLite client.

**Recent items across all feeds:**

```sql
SELECT i.published_date, f.title AS feed, i.title, i.link
FROM items i JOIN feeds f ON f.url = i.feed_url
WHERE i.archived = 0
ORDER BY i.published_date DESC
LIMIT 50;
```

**Items mentioning a topic, best matches first:**

The same index `feedspool items --search` and `?q=` use, queried directly.
Note the table is joined unaliased — `MATCH` and `bm25()` need the FTS table's
own name, not an alias:

```sql
SELECT i.published_date, i.title, i.link
FROM items i
JOIN items_fts ON items_fts.rowid = i.id
WHERE items_fts MATCH '"container networking"'
  AND i.archived = 0
ORDER BY bm25(items_fts, 10.0, 4.0, 1.0) ASC
LIMIT 20;
```

`MATCH` takes raw FTS5 syntax here, not the small query language the CLI and
API accept — quote a phrase yourself, and `AND`/`OR`/`NOT`/`NEAR`/`col:` are
live operators rather than literal text.

**Feeds that have not produced anything recently:**

```sql
SELECT url, title, latest_item_date
FROM feeds
WHERE latest_item_date < datetime('now', '-30 days')
   OR latest_item_date IS NULL
ORDER BY latest_item_date ASC NULLS FIRST;
```

**Feeds that consistently fail:**

```sql
SELECT url, error_count, last_error, last_fetch_time
FROM feeds
WHERE error_count > 3
ORDER BY error_count DESC;
```

**Items missing unfurl metadata:**

```sql
SELECT i.link
FROM items i
LEFT JOIN url_metadata m ON m.url = i.link
WHERE i.archived = 0 AND m.url IS NULL;
```

**Item count per feed:**

```sql
SELECT f.title, COUNT(i.id) AS items
FROM feeds f LEFT JOIN items i ON i.feed_url = f.url AND i.archived = 0
GROUP BY f.url
ORDER BY items DESC;
```

## Workflow Recipes

**Subscribe from a public OPML and render:**

```bash
curl -o feeds.opml https://example.com/list.opml
feedspool fetch --format opml --filename feeds.opml --with-unfurl
feedspool render --feeds feeds.opml --format opml
feedspool serve
```

**Refresh everything in the spool:**

```bash
feedspool fetch                # all feeds in DB
feedspool unfurl               # backfill missing metadata
feedspool render
```

**Find what's new since yesterday:**

```bash
feedspool render --max-age 24h --output ./build-daily
```

…or via SQL:

```sql
SELECT i.published_date, f.title, i.title, i.link
FROM items i JOIN feeds f ON f.url = i.feed_url
WHERE i.first_seen > datetime('now', '-1 day') AND i.archived = 0
ORDER BY i.first_seen DESC;
```

**Drop everything not in your subscription list, then trim old items:**

```bash
feedspool purge --format opml --filename feeds.opml --age 30d --dry-run
feedspool purge --format opml --filename feeds.opml --age 30d
```

**Rebuild from scratch:**

```bash
rm feeds.db build/
feedspool init
feedspool fetch --format opml --filename feeds.opml --with-unfurl
feedspool render
```

**Backup the spool:** `cp feeds.db feeds.db.bak` while the tool is idle, or
use `sqlite3 feeds.db ".backup feeds.db.bak"` for a hot copy.

## Behavior Notes and Gotchas

### Quick-save renders no buttons when it cannot reach Linkding

The "+ Later" bookmark pill is opt-in per browser and degrades to nothing: if
the configured Linkding URL is unset, unreachable, or rejects the token, no
buttons are rendered and no error is shown. The page is public, so most readers
have no Linkding and a banner would be noise for them.

Two consequences worth knowing before debugging: the feature requires an HTTPS
gateway answering CORS preflight in front of Linkding (stock Linkding cannot be
called cross-origin at all), and the buttons only work on the origin that
gateway allows. A passing `curl` proves neither, because curl does not enforce
CORS. See [docs/quick-save.md](docs/quick-save.md).

### Published-date clamping

Many feeds emit timestamps that are wrong: future-dated items, epoch zero,
or values from before 2000. feedspool clamps every item's `published_date`
into a sane range when ingesting:

- A `published_date` later than `now()` is clamped down to the item's
  `first_seen` value (or `now()` if `first_seen` is unknown). This stops
  feeds-from-the-future from sticking at the top of every render.
- A `published_date` before 2000-01-01 is clamped *up* to 2000-01-01 — this
  catches epoch-zero defaults from broken feeds.
- The unclamped value is preserved inside `item_json` if you need it.

`feeds.latest_item_date` is computed from the clamped values, so feed
ordering reflects clamped reality, not what the feed claims.

### Conditional HTTP and `--force`

On every fetch, feedspool sends `If-None-Match` (from stored ETag) and
`If-Modified-Since` (from stored Last-Modified). A `304 Not Modified`
response counts as a cache hit: items aren't re-processed and
`last_successful_fetch` is *not* updated. Pass `--force` to drop the
conditional headers and refetch unconditionally — useful when a feed's
content changed but its server lies about it.

### Subscription list is the source of truth

`subscribe` and `unsubscribe` modify the OPML/text file only — they don't
touch the database. The database accumulates whatever you fetch. To bring
the DB back in line with the subscription list, run `purge --format <fmt>
--filename <file>` (or `fetch --remove-missing`).

OPML outlines may carry per-feed `userAgent`, `type`, and `selector` attributes.
An OPML-backed fetch synchronizes those attributes before making requests.
Directory mode does the same across all OPML files and rejects conflicting
values for one URL. Removing `userAgent` restores feedspool's default
User-Agent; removing `type` restores RSS parsing. Text lists cannot store
per-feed configuration.

### What `purge` actually deletes

Age-based purge deletes *archived* items only. Live items are never
deleted by age. The `--min-items` floor protects the N most recent items
per feed regardless of age, so a feed that goes quiet doesn't lose its
entire history at once.

Feed-list cleanup deletes feeds whose URL is not in the subscription file,
along with all of their items via cascade. Run with `--dry-run` first.

### Unfurl retry semantics

A previous unfurl attempt with status 2xx is final and never retried.
Failed attempts are eligible for retry only after `--retry-after` has
elapsed since `last_fetch_at`. Use `--retry-immediate` to override that
window. By default, `robots.txt` is consulted before each fetch; pass
`--skip-robots` to bypass it.

### Concurrency and rate limiting

There is no per-host rate limiting. The only knob is `--concurrency`
(default 32 for both `fetch` and `unfurl`). Lower it if you're hammering a
small upstream.

### GUID deduplication

Some feeds (notably the BBC) emit GUIDs that change on every fetch by
appending a fragment. feedspool normalizes the GUID by stripping the
fragment and falling back to a hash of `link + title` when needed, so the
same item doesn't get re-inserted on every refresh.

### HTML entity decoding

Feed titles, descriptions, content, and summaries are unescaped on ingest
so that consumers get plain HTML, not double-encoded entities.

### Concurrent reads while running

SQLite supports multiple readers, so you can `sqlite3 feeds.db` while a
fetch is in progress. Avoid concurrent writes (e.g., two `feedspool fetch`
processes against the same DB).

## Docker Reference

The `lmorchard/feedspool` image bundles feedspool with cron and a
generated config that fetches every 30 minutes and serves on port 8889.

Published as a multi-arch manifest for `linux/amd64` and `linux/arm64`, so
Docker pulls the right image for the host without a `--platform` flag. That
covers Apple Silicon, Raspberry Pi 4/5, and ARM cloud instances natively.

### Volume layout

Mount a host directory at `/data`. Inside it:

| Path | Purpose |
|---|---|
| `feeds.d/` | Directory of feed lists (auto-detected); enables [Multi-Site Directory Mode](#multi-site-directory-mode) |
| `feeds.txt` *or* `feeds.opml` | Subscription file (auto-detected) |
| `feedspool.yaml` | Optional; auto-generated from a template if missing |
| `feeds.db` | Created automatically |
| `build/` | Rendered HTML, served by the container |

`feeds.d/` takes precedence over `feeds.txt`/`feeds.opml` when more than one
is present — the entrypoint checks for it first, and a generated config
points `feedlist.dir` at it instead of `feedlist.filename`/`feedlist.format`.

### Environment variables

| Var | Default | Effect |
|---|---|---|
| `PORT` | `8889` | HTTP server port (also exposed by `EXPOSE`) |
| `CRON_SCHEDULE` | `*/30 * * * *` | Cron expression for periodic fetch+render |

### Quick start

```bash
mkdir feedspool-data
echo "https://feeds.bbci.co.uk/news/rss.xml" > feedspool-data/feeds.txt
docker run -d -p 8889:8889 -v ./feedspool-data:/data lmorchard/feedspool:latest
```

### docker-compose

```yaml
services:
  feedspool:
    image: lmorchard/feedspool:latest
    ports:
      - "8889:8889"
    volumes:
      - ./feedspool-data:/data
    environment:
      - PORT=8889
    restart: unless-stopped
```

### One-shot operations

```bash
docker run --rm -v ./feedspool-data:/data lmorchard/feedspool:latest init
docker run --rm -v ./feedspool-data:/data lmorchard/feedspool:latest fetch
docker run --rm -v ./feedspool-data:/data lmorchard/feedspool:latest render
```

### Building images locally

- `Dockerfile` — multi-stage build from source. Slower, fully
  self-contained: `docker build -t feedspool .`
- `Dockerfile.prebuilt` — single-stage build from an existing binary,
  used by CI: `make build && docker build -f Dockerfile.prebuilt -t feedspool .`

### Troubleshooting

```bash
docker logs <name>
docker exec -it <name> /bin/sh
docker exec <name> /usr/local/bin/feedspool fetch
```

Common issues: host directory permissions, wrong path in `feedspool.yaml`,
or an empty/missing subscription file.

## Custom Templates and Assets

The default templates and CSS are embedded in the binary. Extract them and
point `render` at the copies to customize.

```bash
feedspool init --extract-templates --extract-assets
# edit ./templates/index.html and ./assets/style.css
feedspool render --templates ./templates --assets ./assets
```

The site uses HTML `<details>` for collapsible items, supports pagination
via `--feeds-per-page`, and exposes feed descriptions as tooltips.

## Exit Codes

- `0` — success
- `1` — any error (bad flags, DB error, network failure, validation, etc.)

There is currently no distinction between error classes via exit codes;
parse stderr or use `--json` for structured failure output where available.
