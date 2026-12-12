/**
 * Lazy YouTube embed player loader.
 *
 * Video items start with `data-src` (no `src`) so a page with dozens of videos
 * loads zero players up front. Two paths activate them:
 *   1. List view: native `<details class="item-video">` `toggle` event
 *      promotes `data-src` -> `src` on open, and strips `src` on collapse so
 *      closed players stop decoding.
 *   2. Card view lightbox: `lightbox-overlay` clones `.item-content` into the
 *      modal without toggling `<details>`, so `populateLightbox` calls
 *      `activateYouTubePlayers(contentClone)` directly.
 */

export function activateYouTubePlayers(root) {
    if (!root) return;
    const iframes = root.querySelectorAll('iframe.youtube-player[data-src]');
    iframes.forEach((iframe) => {
        if (!iframe.getAttribute('src')) {
            iframe.setAttribute('src', iframe.getAttribute('data-src'));
        }
    });
}

// `toggle` does not bubble, so listen in the capture phase on document so
// dynamically injected feeds from <link-loader> are covered automatically.
document.addEventListener('toggle', (event) => {
    const details = event.target;
    if (!details || !details.classList || !details.classList.contains('item-video')) {
        return;
    }
    const iframe = details.querySelector('iframe.youtube-player');
    if (!iframe) return;

    if (details.open) {
        const dataSrc = iframe.getAttribute('data-src');
        if (dataSrc && !iframe.getAttribute('src')) {
            iframe.setAttribute('src', dataSrc);
        }
    } else if (iframe.getAttribute('src')) {
        // Collapsing drops the player so many open videos do not keep
        // decoding in the background; the URL stays in data-src to reload.
        iframe.removeAttribute('src');
    }
}, true);
