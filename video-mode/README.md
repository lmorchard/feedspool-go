# feedspool — video mode

A custom template set for [feedspool](../../README.md) that renders YouTube
items as **embedded players** instead of plain link cards. Everything else is
unchanged — non-YouTube items fall back to the stock rendering.

## What it does

For any item whose link is a YouTube video URL (`watch?v=`, `youtu.be/`,
`/embed/`, `/shorts/`, `/live/`), `feed.html` emits a collapsed card with the
video's thumbnail and a ▶ overlay. Expanding it reveals an inline
`youtube-nocookie.com` iframe player (privacy-friendly, no cookies until play).

Non-video items render exactly as the stock template does, so this template can
be pointed at a mixed feed list without harming the non-video feeds.

## Usage

```bash
feedspool build  --templates ./video-mode/templates --output ./site
# or, on an already-fetched database:
feedspool render --templates ./video-mode/templates --output ./site --max-age 7d
```

## Requirements

- A feedspool build that includes the `youtubeID` template helper
  (`internal/renderer/templates.go`). If it is missing, the template fails to
  parse because the function is unknown.

## How it works

- `templates/feed.html` — the per-feed page. It computes `{{$vid := youtubeID .Link}}`
  per item and branches: video → thumbnail card + embed; otherwise → the stock
  item markup.
- The rest of the page (index, topics, site index) uses feedspool's embedded
  defaults, so only `feed.html` needs to be customized.
- Video-mode CSS is injected in a `<style>` block scoped to `.item-video` /
  `.video-embed`, so it does not leak into the stock styles.
- **Players load lazily.** A player starts with only `data-src` (no `src`), so a
  page with 50 videos loads zero players up front. A small inline script
  promotes `data-src` → `src` when the item's `<details>` is opened (with
  `?autoplay=1`), and drops `src` again when it is collapsed — so many open
  videos do not keep decoding in the background. Verified in-browser: N open
  items → exactly N live players.

## Files

- `templates/feed.html` — the customized per-feed template.
