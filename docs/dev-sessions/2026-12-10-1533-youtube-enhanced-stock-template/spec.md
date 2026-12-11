# Dev Session Spec: YouTube-Enhanced Stock Template (reusable item partial)

## Overview

Today the **stock** `templates/feed.html` renders every item the same way: a
`<details class="item">` whose expanded body is a `<content-isolation-iframe>`
loading the item's content/summary. A YouTube link therefore renders the whole
YouTube page inside a sandboxed iframe — heavy and clunky.

A separate `video-mode/templates/feed.html` template already solves this: it
detects YouTube links via the `youtubeID` helper and renders a thumbnail card
that expands into a lazy `youtube-nocookie.com` embed. But it lives in a
**separate template set**, so using it requires either a dedicated site
(`--templates video-mode/templates`) or, in directory mode, forces video markup
onto *every* site.

This session **folds the YouTube enhancement into the stock template** as a
**reusable item partial**, so *any* site renders YouTube links as embeds —
no per-site template selection required. The item body becomes a named
sub-template, overridable independently, with the YouTube branch as a special
case inside it.

## Goals

1. Extract the per-item `<details class="item">…</details>` body into a
   **reusable named partial**, selected by a template reference, not copy-paste.
2. Inside that partial, branch on YouTube: if `youtubeID .Link` is non-empty,
   render the thumbnail + lazy `youtube-nocookie.com` embed; otherwise render
   the existing generic `content-isolation-iframe` body.
3. Scope the video CSS so non-video items are visually unaffected.
4. Carry the lazy-load script (promote `data-src` → `src` on open, drop `src` on
   close) into the stock template, so a page with many videos loads no players
   up front.
5. Leave non-YouTube rendering **byte-for-byte unchanged**.
6. Keep `video-mode/templates/feed.html` working (it may become redundant but
   must not break).

## Non-Goals

- Per-site template selection (separate issue: feedspool-go#91).
- Supporting non-YouTube video providers.
- Changing the thumbnail/metadata pipeline for non-video items.
- Removing `video-mode/` (kept as the "pure video site" variant).

## Design

### The partial

Introduce a named sub-template for the item body. Two shapes were considered:

- **Multi-file template set** — a new `templates/_item_content.html` parsed
  alongside `feed.html`. This requires upgrading `LoadTemplateFromFS`
  (`internal/renderer/templates.go`) from single-file `tmpl.Parse(content)` to
  parsing a *set* of files, so `{{template "item_content" .}}` resolves across
  files, and so a custom template dir can override just the partial.
- **In-file `{{define}}`** — declare `{{define "itemContent"}}…{{end}}` inside
  `feed.html` and invoke with `{{template "itemContent" .}}`. No loader change.

**Decision: the multi-file set.** The whole value of a "reusable partial" is
being able to override *just that piece* from a custom template directory
(`--templates`). An in-file `{{define}}` cannot be independently overridden,
which defeats the purpose. The loader change is small and testable, and it also
positions us for per-site overrides later (#91).

### Loader change

`LoadTemplateFromFS` currently reads one file and parses it. Change it to:

1. Read the requested template plus any `_*.html` partials from the same
   filesystem (embedded or custom).
2. Parse them into one template set so named references resolve.
3. Preserve current behavior when no partials exist (single-file templates
   keep working unchanged).

`iframe_content.html` handling stays as-is (it is parsed as its own template to
build the `iframeContent` func, not as part of the feed template set).

### The partial content

`templates/_item_content.html` defines `itemContent`. Given the current item and
the page context it needs (`$.Metadata` for thumbnails), it renders:

```
{{define "itemContent"}}
{{$vid := youtubeID .Link}}
{{if $vid}}
  <details class="item item-video">
    <summary class="item-summary">
      …video-thumb (mqdefault.jpg) + ▶ overlay…
      …item-info: title link + "YouTube video · date"…
      …item-date…
    </summary>
    <div class="item-content video-embed">
      <iframe class="youtube-player"
              data-src="https://www.youtube-nocookie.com/embed/{{$vid}}?autoplay=1"
              title="{{.Title}}" allow="…" allowfullscreen></iframe>
    </div>
  </details>
{{else}}
  <details class="item">
    …existing stock item markup verbatim…
  </details>
{{end}}
{{end}}
```

The **stock branch is copied verbatim** from the current `feed.html` (lines
55-104) so non-video output is unchanged. The **video branch is lifted from
`video-mode/templates/feed.html`** (lines 77-104).

**Open question for implementation:** `$.Metadata` is keyed for the *page*
context; inside `{{range .Items}}` the partial is invoked per item. The partial
receives the item as `.`, but needs `$.Metadata` for the thumbnail lookup in the
*generic* branch. Resolve by passing an explicit context struct to the partial
(item + metadata) rather than relying on `.`/`$`, OR by keeping `Metadata` a
field the partial can reach. Decide during plan; note it now because it is the
one real wrinkle.

### CSS

Add the video CSS (from `video-mode/templates/feed.html` lines 9-27) into the
stock template's `<style>`, scoped to `.item-video` / `.video-embed` so generic
items are untouched. This means the stock `feed.html` gains a `<style>` block it
did not have — acceptable, and the same pattern video-mode uses.

### Lazy-load script

Add the `toggle`-capture lazy-load script (video-mode lines 171-191) to the
stock template. It only acts on `.item-video` elements, so non-video pages are
unaffected.

## Files

| File | Change |
|---|---|
| `internal/renderer/templates.go` | Parse template + `_*.html` partials as a set |
| `internal/renderer/templates/feed.html` | Item body becomes `{{template "itemContent" .}}`; add video CSS + lazy script |
| `internal/renderer/templates/_item_content.html` | **New.** The `itemContent` partial with the YouTube branch |
| `internal/renderer/templates_test.go` (or equiv) | Partial resolves; YouTube branch selected; non-YouTube unchanged |
| `MANUAL.md` | Note that the stock template handles YouTube links natively |

## Acceptance

- Rendering a feed with a YouTube item and a non-YouTube item produces: the
  YouTube item as a thumbnail + lazy embed card; the non-YouTube item exactly as
  today.
- A custom template dir providing its own `_item_content.html` overrides the
  partial (proves the seam).
- `make check` green.
- A rendered site with N YouTube items loads **zero** player iframes until an
  item is expanded (verify in a browser: N open items → N live players).

## Reference

- `video-mode/templates/feed.html` — the video branch to lift (lines 74-105),
  the lazy script (171-191), the scoped CSS (9-27)
- `internal/renderer/templates.go` — `LoadTemplateFromFS` (single-file parse),
  `youtubeID` helper (already registered in the FuncMap)
- `docs/dev-sessions/2026-08-22-1019-multi-opml-sites/spec.md` — directory mode
- feedspool-go#91 — per-site overrides (deferred; this session is the cheaper path)
