# Quick-save to Linkding

feedspool renders static pages. It has no backend and stores no credentials, but
it can still bookmark items into a Linkding instance from the reader's browser.
This document covers what that costs and how to make it work.

Implementations: `internal/renderer/assets/js/quick-save.js` (behavior), the
Options drawer in `internal/renderer/templates/{feed,index,topics}.html`
(configuration inputs).

## What it does

Once configured and reachable, every feed item gets a small pill beside its date:

| Item kind | Pill | Linkding tag written |
|---|---|---|
| video | `+ Later` / "+ Watch Later" | `watch-later` |
| everything else | `+ Later` / "+ Read Later" | `read-later` |

The button writes a bookmark with `unread: true`, so it lands in Linkding's
unread queue. Clicking again re-saves the same list. Linkding treats `tag_names`
as the full desired set, so this is idempotent and will not duplicate the
bookmark.

The visible text is one word for both kinds. The full phrasing is applied as
`aria-label` and `title`, so screen readers and tooltips still say which one it
is.

## Why this needs a CORS proxy

This is the part that surprises people, and the reason the feature cannot work
against a stock Linkding over plain LAN HTTP.

A feedspool page is served over HTTPS. Linkding is typically plain HTTP on a LAN
or tailnet address. Three separate things block a direct `fetch()`:

1. **Mixed content.** An `https://` page may not call `http://`. The browser
   blocks the request before it leaves.
2. **CORS.** Linkding sends no `Access-Control-Allow-Origin`. Cross-origin JS
   cannot read the response.
3. **Preflight 401.** Linkding's DRF authentication runs before view dispatch,
   so an unauthenticated `OPTIONS /api/bookmarks/` returns **401 with no CORS
   headers**. The browser never sends the real request.

None of these can be fixed from feedspool. The fix is a gateway that terminates
real HTTPS and answers preflight itself. In this homelab that is the
**tailnet CORS gateway** (`tailnet-proxy` on `myriad-docker`), documented in
`lmorchard-homelab/docs/apps/tailnet-proxy.md`. Its base URL is:

```
https://myriad-docker.bun-velociraptor.ts.net/linkding
```

That is the value to enter as the Linkding URL. Enter the gateway base, not
Linkding's own port — the gateway strips the `/linkding` prefix before proxying,
so Linkding itself needs no configuration.

**If you are not on this homelab**, you need some equivalent: an HTTPS endpoint
in front of Linkding that answers `OPTIONS` with CORS headers, on an origin the
browser can reach. feedspool does not ship one and cannot provide one, because
CORS is a property of network topology rather than of the page.

## The origin constraint

The gateway's `Access-Control-Allow-Origin` is a fixed value: the origin of the
one site it was built for. A request from any other origin fails preflight.

Consequences:

- The buttons only work on the origin the gateway allows. In this homelab that
  is `https://feedspool.lmorchard.com`.
- They will **not** work from `http://myriad-docker:8889`, from a local
  `feedspool serve`, or from any other hostname, even on the same tailnet.
- Serving the same build at two hostnames does not give you a second working
  origin.

To use a different origin, add it to the gateway's allowlist or stand up a
second gateway. The build is identical either way; this is purely deployment.

## Configuration

Per browser, not per server. Nothing is stored in the build, and no credentials
reach the operator.

1. Open the ⚙ **Options** drawer on any feedspool page and find the
   **Linkding (optional)** group.
2. **Server URL** — the gateway base, e.g.
   `https://myriad-docker.bun-velociraptor.ts.net/linkding`. No trailing slash
   needed; trailing slashes are trimmed.
3. **API token** — from Linkding's own UI: **Settings → API Token**.
4. Reload the page, or just change a field: both inputs re-run the gate
   immediately.

Both values live in this browser's `localStorage`, under
`feedspool.linkdingUrl` and `feedspool.linkdingToken`. **A second machine starts
unconfigured** — set them again there. Clearing a field removes that value.

The token is sent only to the URL you entered, in an `Authorization` header. It
is a Linkding API token, not a feedspool credential. Prefer a token scoped to
what you need over a broad one.

## Failure is silent by design

An absent button is the normal sign that something is wrong. There is no error
banner and no layout shift, because the page is public and most readers have no
Linkding at all.

On every page load, if both fields are set, feedspool probes
`GET {url}/api/user/profile/` with a **2-second** timeout. That endpoint
requires auth, so a 200 proves reachability *and* a valid token in one request.
If it does not return 2xx, no buttons are rendered anywhere.

That covers several distinct causes with one visible symptom:

| Cause | What you see |
|---|---|
| Fields empty | no buttons |
| Off the tailnet / host unreachable | no buttons |
| Gateway down or misconfigured | no buttons |
| Wrong URL (e.g. Linkding's port, not the gateway) | no buttons |
| Bad or revoked token | no buttons |
| Origin not on the gateway allowlist | no buttons |

**Diagnose in the browser console**, not by re-checking the token. A blocked
cross-origin request logs a CORS or mixed-content error there. `curl` from a
shell will succeed while the browser still refuses, so a passing `curl` is not
evidence the page will work — it does not enforce CORS.

## Network and privacy notes

- The token sits in `localStorage`. Any script on that origin can read it. That
  is acceptable for a static site you control; do not add third-party scripts to
  a build where quick-save is in use.
- Saving sends the item's URL and title to Linkding. That is the point of the
  feature, but it does mean the page's contents travel to your bookmark server
  when you click.
- Do not point the URL at a public endpoint. This path is intended for a
  tailnet-only gateway, and the gateway documentation is explicit that it must
  never be exposed with `tailscale funnel`.

## Related

- `lmorchard-homelab/docs/apps/tailnet-proxy.md` — the gateway's architecture,
  the preflight rule, `bind 127.0.0.1` gotcha, and how to add another service.
- `internal/renderer/assets/js/quick-save.js` — file header restates the
  degrade-to-nothing contract for anyone editing it.
