package renderer

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// newMixedWorkflow seeds one feed with a YouTube item and a plain item, so the
// feed page exercises both branches of the itemContent partial.
func newMixedWorkflow(t *testing.T) *WorkflowConfig {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if err := db.UpsertFeed(&database.Feed{
		URL:                 testFeedURL,
		Title:               "Mixed",
		LastFetchTime:       now,
		LastSuccessfulFetch: now,
		LatestItemDate:      sql.NullTime{Time: now, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}

	seed := []struct {
		guid, title, link, summary string
	}{
		{"vid", "A YouTube Video", testVideoWatchURL, "video desc"},
		{"post", "A Normal Post", "https://example.com/post1", "normal content here"},
	}
	for i, s := range seed {
		if err := db.UpsertItem(&database.Item{
			FeedURL:       testFeedURL,
			GUID:          s.guid,
			Title:         s.title,
			Link:          s.link,
			Summary:       s.summary,
			PublishedDate: now.Add(time.Duration(-i) * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	return &WorkflowConfig{
		MaxAge:    testMaxAge24h,
		OutputDir: filepath.Join(tmpDir, "build"),
		Database:  dbPath,
	}
}

// TestFeedPageRendersYouTubeEmbed verifies the stock template renders a YouTube
// link as a lazy youtube-nocookie embed (the video branch of the partial).
func TestFeedPageRendersYouTubeEmbed(t *testing.T) {
	cfg := newMixedWorkflow(t)

	if _, err := ExecuteWorkflow(cfg); err != nil {
		t.Fatalf("ExecuteWorkflow() error = %v", err)
	}

	page, err := os.ReadFile(feedPagePath(t, cfg.OutputDir))
	if err != nil {
		t.Fatalf("failed to read feed page: %v", err)
	}
	html := string(page)

	want := []string{
		// Video branch: thumbnail + lazy nocookie embed, no src until opened.
		`class="item item-video"`,
		`https://i.ytimg.com/vi/` + testVideoID + `/mqdefault.jpg`,
		`data-src="https://www.youtube-nocookie.com/embed/` + testVideoID + `?autoplay=1"`,
		`class="youtube-player"`,
	}
	for _, w := range want {
		if !strings.Contains(html, w) {
			t.Errorf("feed page missing video-branch fragment %q", w)
		}
	}

	// The player must NOT be eagerly loaded: no `src=` on the youtube iframe.
	if strings.Contains(html, `<iframe src="https://www.youtube-nocookie.com`) {
		t.Errorf("youtube player is eagerly loaded (src set); expected data-src only")
	}
}

// TestFeedPageRendersGenericItem verifies a non-YouTube link still renders the
// stock generic branch: the content-isolation-iframe, not a video card.
func TestFeedPageRendersGenericItem(t *testing.T) {
	cfg := newMixedWorkflow(t)

	if _, err := ExecuteWorkflow(cfg); err != nil {
		t.Fatalf("ExecuteWorkflow() error = %v", err)
	}

	page, err := os.ReadFile(feedPagePath(t, cfg.OutputDir))
	if err != nil {
		t.Fatalf("failed to read feed page: %v", err)
	}
	html := string(page)

	if !strings.Contains(html, `<details class="item">`) {
		t.Errorf("feed page missing the generic item branch")
	}
	if !strings.Contains(html, "content-isolation-iframe") {
		t.Errorf("generic item missing the content-isolation-iframe body")
	}
	// Only the YouTube item should carry the video class.
	if n := strings.Count(html, `class="item item-video"`); n != 1 {
		t.Errorf("expected exactly 1 video card, found %d", n)
	}
}

// TestCustomPartialOverridesEmbedded proves the partial is independently
// overridable: a custom template directory supplying its own
// _item_content.html replaces the embedded one, while feed.html (absent from
// the custom dir) falls back to the embedded copy and still resolves
// {{template "itemContent" .}}.
func TestCustomPartialOverridesEmbedded(t *testing.T) {
	dir := t.TempDir()

	// Custom partial defines itemContent with a sentinel the embedded copy
	// does not contain.
	const sentinel = "CUSTOM_PARTIAL_SENTINEL"
	customPartial := `{{define "itemContent"}}` + sentinel + `{{end}}`
	if err := os.WriteFile(filepath.Join(dir, "_item_content.html"), []byte(customPartial), 0o600); err != nil {
		t.Fatal(err)
	}

	tmpl, err := LoadCustomTemplate(dir, "feed.html")
	if err != nil {
		t.Fatalf("LoadCustomTemplate() error = %v", err)
	}

	// The template set must contain the custom definition.
	defined := tmpl.Lookup("itemContent")
	if defined == nil {
		t.Fatal(`"itemContent" not defined in the custom template set`)
	}
	if !strings.Contains(defined.Tree.Root.String(), sentinel) {
		t.Errorf("custom _item_content.html did not override the embedded partial")
	}
}

// TestSharedAssetsIncludeYouTubePlayerAndLightboxWiring verifies the video CSS
// and lazy-player JS live in the shared asset bundle (so index.html via
// <link-loader> and card-view lightbox both work, not only standalone feed.html).
func TestSharedAssetsIncludeYouTubePlayerAndLightboxWiring(t *testing.T) {
	cfg := newMixedWorkflow(t)

	if _, err := ExecuteWorkflow(cfg); err != nil {
		t.Fatalf("ExecuteWorkflow() error = %v", err)
	}

	const (
		itemCSS    = "css/item.css"
		activateFn = "activateYouTubePlayers"
	)
	checks := []struct {
		rel  string
		want string
	}{
		{itemCSS, "aspect-ratio: 16 / 9"},
		{itemCSS, ".youtube-player"},
		{"js/youtube-player.js", activateFn},
		{"js/lightbox-overlay.js", activateFn},
		{"index.js", "./js/youtube-player.js"},
	}
	for _, c := range checks {
		b, err := os.ReadFile(filepath.Join(cfg.OutputDir, c.rel))
		if err != nil {
			t.Fatalf("failed to read %s: %v", c.rel, err)
		}
		if !strings.Contains(string(b), c.want) {
			t.Errorf("%s missing %q", c.rel, c.want)
		}
	}
}
