/**
 * Quick-save to Linkding.
 *
 * Adds a one-click bookmark affordance to every item:
 *   - "+ Watch Later" on video items  -> tag `watch-later`
 *   - "+ Read Later"  on other items  -> tag `read-later`
 *
 * The page is served publicly; Linkding is a tailnet-only service on a
 * different origin. So this feature is strictly opt-in and strictly
 * degrade-to-nothing:
 *
 *   - It does nothing at all until the reader supplies a Linkding URL and API
 *     token in the Options drawer.
 *   - On every page load it probes the configured URL with a short timeout. If
 *     the probe does not succeed (off the tailnet, service down, bad token) the
 *     buttons are never rendered — no error banner, no layout shift.
 *   - Configuration lives only in this browser's localStorage. The token is
 *     never part of the static build and never sent anywhere except the
 *     configured URL.
 *
 * The cross-origin call works because a tailnet gateway answers CORS preflight
 * on Linkding's behalf; see lmorchard-homelab docs/apps/tailnet-proxy.md and,
 * for the reader-facing setup (URL, token, origin constraint, silent-failure
 * diagnosis), this repo's docs/quick-save.md.
 */

const STORAGE_URL = 'feedspool.linkdingUrl';
const STORAGE_TOKEN = 'feedspool.linkdingToken';
const PROBE_TIMEOUT_MS = 2000;

const TAGS = {
    video: 'watch-later',
    article: 'read-later',
};

const LABELS = {
    video: '+ Watch Later',
    article: '+ Read Later',
};

// Visible text on the pill. One word for both kinds: it reads correctly for
// "read later" and "watch later" alike, and two words made the pill wide
// enough to crowd the date. The full phrasing stays in LABELS, applied as
// aria-label and title, so nothing is lost to a screen reader or a tooltip.
const BUTTON_TEXT = 'Later';

// Compact glyphs for the button's state indicator; the accessible name lives in
// LABELS (applied as aria-label and title).
const GLYPHS = {
    idle: '+',
    saving: '…',
    saved: '✓',
    error: '✗',
};

/** Read the configured Linkding base URL, trimmed of trailing slashes. */
function configuredUrl() {
    return (localStorage.getItem(STORAGE_URL) || '').trim().replace(/\/+$/, '');
}

function configuredToken() {
    return (localStorage.getItem(STORAGE_TOKEN) || '').trim();
}

function isConfigured() {
    return configuredUrl() !== '' && configuredToken() !== '';
}

/** fetch() with an AbortController deadline, so a black-holed tailnet host
 *  cannot hang the page. */
async function fetchWithTimeout(url, options, timeoutMs) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
        return await fetch(url, { ...options, signal: controller.signal });
    } finally {
        clearTimeout(timer);
    }
}

/**
 * Probe the configured Linkding instance.
 *
 * `/api/user/profile/` requires auth, so a 200 proves both reachability and a
 * valid token in one request. Any other outcome means "not usable from here".
 */
async function probeLinkding() {
    const base = configuredUrl();
    const token = configuredToken();
    if (!base || !token) return false;

    try {
        const response = await fetchWithTimeout(
            `${base}/api/user/profile/`,
            { headers: { Authorization: `Token ${token}` } },
            PROBE_TIMEOUT_MS,
        );
        return response.ok;
    } catch (err) {
        // Network error, abort, CORS rejection: all mean "not available".
        return false;
    }
}

async function saveBookmark(url, title, tag) {
    const base = configuredUrl();
    const token = configuredToken();
    const body = {
        url,
        title: title || url,
        // Linkding treats tag_names as the full desired set; a re-save with the
        // same list is idempotent rather than duplicating the bookmark.
        tag_names: [tag],
        unread: true,
    };

    const response = await fetchWithTimeout(
        `${base}/api/bookmarks/`,
        {
            method: 'POST',
            headers: {
                Authorization: `Token ${token}`,
                'Content-Type': 'application/json',
            },
            body: JSON.stringify(body),
        },
        PROBE_TIMEOUT_MS * 3,
    );
    if (!response.ok) {
        throw new Error(`Linkding returned ${response.status}`);
    }
    return response.json();
}

/**
 * Paint the state glyph.
 *
 * The glyph is its own span so the visible "Later" text survives every state
 * change. Rewriting button.textContent (as this did before the button gained a
 * label) would have erased the label on the first save.
 */
function setButtonState(button, state, glyph) {
    button.dataset.state = state;
    const glyphEl = button.querySelector('.quick-save-glyph');
    if (glyphEl) {
        glyphEl.textContent = glyph;
    } else {
        button.textContent = glyph;
    }
    // The accessible name is the full phrasing and does not change with state,
    // so a reader's label never turns into an ellipsis or a checkmark.
    button.setAttribute('aria-label', button.dataset.ariaLabel || BUTTON_TEXT);
}

/** Build the save button for one item. */
function buildSaveButton(details) {
    const itemUrl = details.dataset.itemUrl || '';
    const itemTitle = details.dataset.itemTitle || '';
    const kind = details.dataset.itemKind === 'video' ? 'video' : 'article';
    const tag = TAGS[kind];

    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'quick-save';
    button.dataset.tag = tag;
    button.dataset.ariaLabel = LABELS[kind];
    button.title = `Save to Linkding with tag "${tag}"`;

    const glyphEl = document.createElement('span');
    glyphEl.className = 'quick-save-glyph';
    glyphEl.setAttribute('aria-hidden', 'true');
    const labelEl = document.createElement('span');
    labelEl.className = 'quick-save-label';
    labelEl.textContent = BUTTON_TEXT;
    button.append(glyphEl, labelEl);

    setButtonState(button, 'idle', GLYPHS.idle);

    button.addEventListener('click', async (event) => {
        // The button lives inside <summary>; stop the click from toggling the
        // <details> element underneath it.
        event.preventDefault();
        event.stopPropagation();

        if (!itemUrl || button.dataset.state === 'saving' || button.dataset.state === 'saved') {
            return;
        }

        setButtonState(button, 'saving', GLYPHS.saving);
        try {
            await saveBookmark(itemUrl, itemTitle, tag);
            setButtonState(button, 'saved', GLYPHS.saved);
            // Allow a deliberate re-save (e.g. after removing the tag) without
            // making an accidental double-click likely.
            setTimeout(() => {
                if (button.dataset.state === 'saved') {
                    setButtonState(button, 'idle', GLYPHS.idle);
                }
            }, 4000);
        } catch (err) {
            // A failed save is worth telling the reader about; it is an action
            // they took, not ambient noise.
            setButtonState(button, 'error', GLYPHS.error);
            setTimeout(() => {
                if (button.dataset.state === 'error') {
                    setButtonState(button, 'idle', GLYPHS.idle);
                }
            }, 4000);
        }
    });

    return button;
}

function addButtonsToDocument() {
    document.querySelectorAll('details.item[data-item-url]').forEach((details) => {
        if (!details.dataset.itemUrl) return;
        if (details.querySelector(':scope > summary > .item-meta > .quick-save')) return;

        const summary = details.querySelector(':scope > summary');
        if (!summary) return;
        // The button belongs in the meta row, beside the date. With no meta row
        // (an older custom template) fall back to the summary so the feature
        // still works rather than silently vanishing.
        const meta = summary.querySelector(':scope > .item-meta');
        (meta || summary).appendChild(buildSaveButton(details));
    });
}

/** Wire the Options-drawer configuration inputs, if this page has them. */
function wireOptionsInputs() {
    const urlInput = document.getElementById('linkding-url');
    const tokenInput = document.getElementById('linkding-token');
    if (!urlInput && !tokenInput) return;

    if (urlInput) {
        urlInput.value = configuredUrl();
        urlInput.addEventListener('change', () => {
            const value = urlInput.value.trim().replace(/\/+$/, '');
            if (value) {
                localStorage.setItem(STORAGE_URL, value);
            } else {
                localStorage.removeItem(STORAGE_URL);
            }
            // Re-run the whole gate: configuration just changed.
            refresh();
        });
    }

    if (tokenInput) {
        tokenInput.value = configuredToken();
        tokenInput.addEventListener('change', () => {
            const value = tokenInput.value.trim();
            if (value) {
                localStorage.setItem(STORAGE_TOKEN, value);
            } else {
                localStorage.removeItem(STORAGE_TOKEN);
            }
            refresh();
        });
    }
}

let available = false;

async function refresh() {
    if (!isConfigured()) {
        available = false;
        document.documentElement.classList.remove('linkding-available');
        document.querySelectorAll('.quick-save').forEach((b) => b.remove());
        return;
    }

    available = await probeLinkding();
    document.documentElement.classList.toggle('linkding-available', available);
    if (available) {
        addButtonsToDocument();
    } else {
        document.querySelectorAll('.quick-save').forEach((b) => b.remove());
    }
}

function init() {
    wireOptionsInputs();
    refresh();
}

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
} else {
    init();
}

// Feeds loaded through <link-loader> arrive after DOMContentLoaded, so watch
// for new items and attach buttons to them as they appear.
const observer = new MutationObserver(() => {
    if (available) addButtonsToDocument();
});
observer.observe(document.documentElement, { childList: true, subtree: true });
