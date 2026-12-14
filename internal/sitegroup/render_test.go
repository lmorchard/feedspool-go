package sitegroup

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
	"github.com/lmorchard/feedspool-go/internal/feedlist"
	"github.com/lmorchard/feedspool-go/internal/renderer"
)

const (
	techOPML                 = "tech.opml"
	comicsOPML               = "comics.opml"
	oneOPML                  = "one.opml"
	twoOPML                  = "two.opml"
	directoryCustomUserAgent = "Custom Reader/1.0"
	maxAge24h                = "24h"
	techTitle                = "Tech"
	comicsTitle              = "Comics"
)

// newTestDB creates an initialized database containing feedA and feedB, each
// with one recent item, and returns its path.
func newTestDB(t *testing.T) string {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "sitegroup_test.db")
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for i, u := range []string{feedA, feedB} {
		if err := db.UpsertFeed(&database.Feed{
			URL:                 u,
			Title:               "Feed",
			LastFetchTime:       now,
			LastSuccessfulFetch: now,
			LatestItemDate:      sql.NullTime{Time: now, Valid: true},
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertItem(&database.Item{
			FeedURL:       u,
			GUID:          string(rune('a' + i)),
			Title:         "Item",
			Link:          u + "/item",
			PublishedDate: now.Add(-time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	return dbPath
}

func TestPlanFetchDedupes(t *testing.T) {
	dir := writeDir(t, map[string]string{
		oneOPML: opmlWith("One", feedA, feedB),
		twoOPML: opmlWith("Two", feedB, feedC),
	})

	plan, err := PlanFetch(dir)
	if err != nil {
		t.Fatalf("PlanFetch() error = %v", err)
	}
	if len(plan.URLs) != 3 {
		t.Errorf("len(URLs) = %d, want 3", len(plan.URLs))
	}
	if plan.References != 4 {
		t.Errorf("References = %d, want 4", plan.References)
	}
	if len(plan.Sites) != 2 {
		t.Errorf("len(Sites) = %d, want 2", len(plan.Sites))
	}
}

func TestPlanFetchCarriesOPMLUserAgents(t *testing.T) {
	dir := writeDir(t, map[string]string{
		oneOPML: `<opml version="2.0"><body><outline xmlUrl="` + feedA + `" userAgent="` +
			directoryCustomUserAgent + `" type="scrape" selector=".post" /></body></opml>`,
		"two.txt": feedA + "\n" + feedB + "\n",
	})

	plan, err := PlanFetch(dir)
	if err != nil {
		t.Fatalf("PlanFetch() error = %v", err)
	}
	if len(plan.FeedConfigs) != 1 {
		t.Fatalf("len(FeedConfigs) = %d, want 1 OPML configuration", len(plan.FeedConfigs))
	}
	if got := plan.FeedConfigs[0]; got.URL != feedA || got.UserAgent != directoryCustomUserAgent {
		t.Errorf("FeedConfigs[0] = %#v, want configured %s", got, feedA)
	}
	if len(plan.ParserConfigs) != 2 {
		t.Fatalf("len(ParserConfigs) = %d, want two unique URLs", len(plan.ParserConfigs))
	}
	if got := plan.ParserConfigs[0]; got.URL != feedA || got.Type != feedlist.FeedTypeScrape ||
		got.ScrapeSelector != ".post" {
		t.Errorf("ParserConfigs[0] = %#v, want OPML scrape config", got)
	}
	if got := plan.ParserConfigs[1]; got.URL != feedB || got.Type != feedlist.FeedTypeRSS {
		t.Errorf("ParserConfigs[1] = %#v, want text-list RSS config", got)
	}
}

func TestPlanFetchRejectsConflictingOPMLUserAgents(t *testing.T) {
	dir := writeDir(t, map[string]string{
		oneOPML: `<opml version="2.0"><body><outline xmlUrl="` + feedA + `" userAgent="First Reader/1.0" /></body></opml>`,
		twoOPML: `<opml version="2.0"><body><outline xmlUrl="` + feedA + `" userAgent="Second Reader/2.0" /></body></opml>`,
	})

	_, err := PlanFetch(dir)
	if err == nil {
		t.Fatal("PlanFetch() error = nil, want conflicting User-Agent error")
	}
	if !strings.Contains(err.Error(), feedA) {
		t.Errorf("PlanFetch() error = %q, want conflicting URL", err)
	}
}

func TestRenderAllBuildsSitesAndIndex(t *testing.T) {
	dir := writeDir(t, map[string]string{
		techOPML:   opmlWith("Tech", feedA),
		comicsOPML: opmlWith("Comics", feedA, feedB),
	})
	out := filepath.Join(t.TempDir(), "build")

	summary, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
	})
	if err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}
	if summary.HasFailures() {
		t.Fatalf("summary has failures: %+v", summary.Sites)
	}
	if len(summary.Sites) != 2 {
		t.Fatalf("len(Sites) = %d, want 2", len(summary.Sites))
	}

	// Sorted by filename: comics before tech.
	if summary.Sites[0].Slug != comicsSlug {
		t.Errorf("Sites[0].Slug = %q, want comics slug", summary.Sites[0].Slug)
	}
	if summary.Sites[0].FeedCount != 2 {
		t.Errorf("comics FeedCount = %d, want 2", summary.Sites[0].FeedCount)
	}
	if summary.Sites[1].FeedCount != 1 {
		t.Errorf("tech FeedCount = %d, want 1", summary.Sites[1].FeedCount)
	}

	for _, path := range []string{
		filepath.Join(out, "index.html"),
		filepath.Join(out, comicsSlug, "index.html"),
		filepath.Join(out, techSlug, "index.html"),
		filepath.Join(out, ManifestName),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected %s to exist: %v", path, err)
		}
	}

	// Existence alone doesn't prove the index actually links each site: an
	// empty "No feed lists found." page would also pass the checks above.
	indexHTML, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("failed to read index.html: %v", err)
	}
	for _, want := range []string{`href="` + comicsSlug + `/"`, `href="` + techSlug + `/"`} {
		if !strings.Contains(string(indexHTML), want) {
			t.Errorf("index.html does not contain %q", want)
		}
	}

	// Guards the spec Non-Goal: the top-level directory index spans every feed
	// list and has no single OPML to draw a title from, so it must stay
	// headed with the default title rather than any one site's name. Checked
	// against the full <h1> tag, not a bare substring, since the page footer
	// legitimately contains "feedspool" in "Generated by feedspool at ...".
	if wantHeading := "<h1>" + renderer.DefaultSiteTitle + "</h1>"; !strings.Contains(string(indexHTML), wantHeading) {
		t.Errorf("index.html does not contain %q", wantHeading)
	}
}

// TestRenderAllTitlesEachSiteFromItsOwnList is an end-to-end check that each
// directory-mode site is titled from its own feed list: no cross-site
// leakage, no fallback to the default title.
//
// Note what this does and does not pin. Assigning the title to the shared
// config (base.SiteTitle) instead of the per-site copy makes this fail.
// Deleting renderOneSite's cfg.SiteTitle assignment outright does not:
// ExecuteWorkflow re-derives the identical title from cfg.FeedsFile through
// the same fallback logic, so the override's effect is invisible here.
func TestRenderAllTitlesEachSiteFromItsOwnList(t *testing.T) {
	dir := writeDir(t, map[string]string{
		techOPML:   opmlWith(techTitle, feedA),
		comicsOPML: opmlWith(comicsTitle, feedA, feedB),
	})
	out := filepath.Join(t.TempDir(), "build")

	summary, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
	})
	if err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}
	if summary.HasFailures() {
		t.Fatalf("summary has failures: %+v", summary.Sites)
	}

	for _, tc := range []struct {
		slug  string
		title string
		other string
	}{
		{slug: comicsSlug, title: comicsTitle, other: techTitle},
		{slug: techSlug, title: techTitle, other: comicsTitle},
	} {
		indexHTML, err := os.ReadFile(filepath.Join(out, tc.slug, "index.html"))
		if err != nil {
			t.Fatalf("failed to read %s/index.html: %v", tc.slug, err)
		}
		got := string(indexHTML)
		for _, want := range []string{"<title>" + tc.title + "</title>", "<h1><a href=\"index.html\" class=\"home-link\">" + tc.title + "</a></h1>"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s/index.html does not contain %q", tc.slug, want)
			}
		}
		if strings.Contains(got, ">"+tc.other+"<") {
			t.Errorf("%s/index.html contains the other site's title %q", tc.slug, tc.other)
		}
		if strings.Contains(got, "<h1><a href=\"index.html\" class=\"home-link\">"+renderer.DefaultSiteTitle+"</a></h1>") {
			t.Errorf("%s/index.html still shows the default title", tc.slug)
		}
	}
}

func TestRenderAllPrunesRemovedList(t *testing.T) {
	dbPath := newTestDB(t)
	out := filepath.Join(t.TempDir(), "build")

	dir := writeDir(t, map[string]string{
		techOPML:   opmlWith("Tech", feedA),
		comicsOPML: opmlWith("Comics", feedB),
	})
	base := &renderer.WorkflowConfig{MaxAge: maxAge24h, OutputDir: out, Database: dbPath}

	if _, err := RenderAll(dir, base); err != nil {
		t.Fatalf("first RenderAll() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, comicsSlug)); err != nil {
		t.Fatalf("comics was not built: %v", err)
	}

	if err := os.Remove(filepath.Join(dir, comicsOPML)); err != nil {
		t.Fatal(err)
	}

	summary, err := RenderAll(dir, base)
	if err != nil {
		t.Fatalf("second RenderAll() error = %v", err)
	}
	if len(summary.Removed) != 1 || summary.Removed[0] != comicsSlug {
		t.Errorf("Removed = %v, want [comics]", summary.Removed)
	}
	if _, err := os.Stat(filepath.Join(out, comicsSlug)); !os.IsNotExist(err) {
		t.Error("comics directory survived pruning")
	}
}

func TestRenderAllReportsSkippedFiles(t *testing.T) {
	dir := writeDir(t, map[string]string{
		goodOPML: opmlWith("Good", feedA),
		badOPML:  badOPMLContent,
	})
	out := filepath.Join(t.TempDir(), "build")

	summary, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
	})
	if err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}
	if len(summary.Skipped) != 1 {
		t.Fatalf("len(Skipped) = %d, want 1", len(summary.Skipped))
	}
	if !summary.HasFailures() {
		t.Error("HasFailures() = false, want true when a file was skipped")
	}
	if _, err := os.Stat(filepath.Join(out, "good", "index.html")); err != nil {
		t.Errorf("the good site should still have built: %v", err)
	}
}

// TestRenderAllCleanDoesNotDestroyOnBadDirectory guards against a data-loss
// bug: --clean must never remove the output root before the input directory
// is known to be valid. A typo'd --dir with --clean must fail without
// touching anything that was already published there.
func TestRenderAllCleanDoesNotDestroyOnBadDirectory(t *testing.T) {
	dir := writeDir(t, map[string]string{notesMD: "no feed lists here"})
	out := t.TempDir()

	survivor := filepath.Join(out, "index.html")
	if err := os.WriteFile(survivor, []byte("previously published"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
		Clean:     true,
	})
	if err == nil {
		t.Fatal("RenderAll() error = nil, want an error for a directory with no feed lists")
	}
	if _, statErr := os.Stat(survivor); statErr != nil {
		t.Errorf("--clean destroyed the output root before validating the input directory: %v", statErr)
	}
}

// TestRenderAllRejectsEmptyOutputDir guards against a data-loss bug: an empty
// OutputDir makes os.RemoveAll a silent no-op, but Prune("") still reads
// ./.feedspool-sites.json and joins slugs against the current working
// directory, so a stale manifest there causes real CWD-relative directories
// to be deleted. RenderAll must reject an empty OutputDir up front, before
// discovering feed lists or touching the filesystem.
func TestRenderAllRejectsEmptyOutputDir(t *testing.T) {
	cwd := t.TempDir()
	danger := filepath.Join(cwd, "important-user-directory")
	if err := os.MkdirAll(danger, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(danger, "precious.txt"), []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `{"version":1,"slugs":["important-user-directory"]}`
	if err := os.WriteFile(filepath.Join(cwd, ManifestName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(cwd)

	feedsDir := writeDir(t, map[string]string{aOPML: opmlWith("A", feedA)})

	_, err := RenderAll(feedsDir, &renderer.WorkflowConfig{OutputDir: "", Database: newTestDB(t)})
	if err == nil {
		t.Fatal("RenderAll() error = nil, want an error for an empty OutputDir")
	}

	if _, statErr := os.Stat(danger); statErr != nil {
		t.Errorf("RenderAll with empty OutputDir touched the CWD: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(danger, "precious.txt")); statErr != nil {
		t.Errorf("RenderAll with empty OutputDir destroyed CWD contents: %v", statErr)
	}
}

func TestRenderAllCleanRemovesOutputRootOnce(t *testing.T) {
	dbPath := newTestDB(t)
	out := filepath.Join(t.TempDir(), "build")
	dir := writeDir(t, map[string]string{
		techOPML:   opmlWith("Tech", feedA),
		comicsOPML: opmlWith("Comics", feedB),
	})

	if err := os.MkdirAll(out, 0o750); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(out, "stale.html")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A marker inside a site's own output subdirectory, not just at the
	// output root: this is what a per-site clean (rather than a single
	// root-level clean) would additionally have the opportunity to remove.
	siteMarkerDir := filepath.Join(out, comicsSlug)
	if err := os.MkdirAll(siteMarkerDir, 0o750); err != nil {
		t.Fatal(err)
	}
	siteMarker := filepath.Join(siteMarkerDir, "leftover.txt")
	if err := os.WriteFile(siteMarker, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  dbPath,
		Clean:     true,
	}); err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("--clean did not remove pre-existing output root contents")
	}
	if _, err := os.Stat(siteMarker); !os.IsNotExist(err) {
		t.Error("--clean did not remove a leftover file inside a site's own output subdirectory")
	}
	if _, err := os.Stat(filepath.Join(out, techSlug, "index.html")); err != nil {
		t.Errorf("site was not built after clean: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, comicsSlug, "index.html")); err != nil {
		t.Errorf("site was not built after clean: %v", err)
	}
}

// TestRenderAllReportsPerSiteFailuresAndKeepsStaleIndexLinks exercises the
// per-site failure path (nothing currently makes ExecuteWorkflow fail except
// an uninitialized database) and, in the same run, the index's stale-link and
// never-built-is-omitted policy: a first pass publishes tech successfully; a
// second pass adds a never-built comics site and points at an uninitialized
// database, so every site fails to render this time.
func TestRenderAllReportsPerSiteFailuresAndKeepsStaleIndexLinks(t *testing.T) {
	dir := writeDir(t, map[string]string{techOPML: opmlWith("Tech", feedA)})
	out := filepath.Join(t.TempDir(), "build")

	// First pass succeeds and publishes tech.
	if _, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
	}); err != nil {
		t.Fatalf("first RenderAll() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, techSlug, "index.html")); err != nil {
		t.Fatalf("tech was not built in the first pass: %v", err)
	}

	// Add a second site that has never built successfully, then re-render
	// against a database that has never been initialized, so every site
	// fails this pass with "database not initialized".
	if err := os.WriteFile(filepath.Join(dir, comicsOPML), []byte(opmlWith("Comics", feedB)), 0o600); err != nil {
		t.Fatal(err)
	}
	badDB := filepath.Join(t.TempDir(), "uninitialized.db")

	summary, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  badDB,
	})
	if err != nil {
		t.Fatalf("second RenderAll() error = %v, want nil: per-site failures must not be fatal", err)
	}
	if !summary.HasFailures() {
		t.Fatal("HasFailures() = false, want true when every site fails to render")
	}
	if len(summary.Sites) != 2 {
		t.Fatalf("len(Sites) = %d, want 2", len(summary.Sites))
	}
	for i := range summary.Sites {
		if summary.Sites[i].Err == nil {
			t.Errorf("Sites[%d].Err = nil, want the uninitialized-database error", i)
		}
	}
	if _, err := os.Stat(filepath.Join(out, ManifestName)); err != nil {
		t.Errorf("manifest was not written despite per-site failures: %v", err)
	}

	// RenderSiteIndex needs no database, so the index must still render, and
	// per the documented policy: previously-built sites stay linked with
	// stale content, and sites that never built are omitted entirely.
	indexHTML, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("failed to read index.html: %v", err)
	}
	index := string(indexHTML)
	if !strings.Contains(index, `href="`+techSlug+`/"`) {
		t.Errorf("index.html does not link the previously-built %s site; stale content should beat a dead link", techSlug)
	}
	if strings.Contains(index, `href="`+comicsSlug+`/"`) {
		t.Errorf("index.html links %s, which never built successfully", comicsSlug)
	}
}

// TestRenderAllDoesNotPublishPartialSiteWithClean is the damage regression for
// #99: with --clean, a run where some sites failed must leave the previously
// published tree alone rather than swapping in a tree missing those sites.
func TestRenderAllDoesNotPublishPartialSiteWithClean(t *testing.T) {
	dir := writeDir(t, map[string]string{techOPML: opmlWith("Tech", feedA)})
	out := filepath.Join(t.TempDir(), "build")

	// First pass publishes a complete site.
	if _, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  newTestDB(t),
		Clean:     true,
	}); err != nil {
		t.Fatalf("first RenderAll() error = %v", err)
	}
	published, err := os.ReadFile(filepath.Join(out, techSlug, "index.html"))
	if err != nil {
		t.Fatalf("first pass did not publish %s: %v", techSlug, err)
	}

	// Second pass: every site fails (uninitialized database) with Clean on.
	badDB := filepath.Join(t.TempDir(), "uninitialized.db")
	summary, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  badDB,
		Clean:     true,
	})
	if err != nil {
		t.Fatalf("second RenderAll() error = %v, want nil", err)
	}
	if !summary.HasFailures() {
		t.Fatal("HasFailures() = false, want true")
	}

	// The previously published site must still be live and unchanged.
	after, err := os.ReadFile(filepath.Join(out, techSlug, "index.html"))
	if err != nil {
		t.Fatalf("published site was replaced by a partial build: %v", err)
	}
	if !bytes.Equal(after, published) {
		t.Error("published site changed despite a failed render pass")
	}

	// And no staging leftovers.
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), filepath.Base(out)+".new-") {
			t.Errorf("staging directory left behind: %s", e.Name())
		}
	}
}

// TestRenderAllIndexTimeWindowMatchesSitePages guards against the index page
// silently disagreeing with what a per-site page shows for the same explicit
// --start/--end window: both must go through the same parsed times and the
// same formatting function, rather than the index echoing the raw,
// unparsed input strings.
func TestRenderAllIndexTimeWindowMatchesSitePages(t *testing.T) {
	dir := writeDir(t, map[string]string{techOPML: opmlWith("Tech", feedA)})
	out := filepath.Join(t.TempDir(), "build")

	start := "2024-01-01T00:00:00Z"
	end := "2024-01-02T00:00:00Z"
	base := &renderer.WorkflowConfig{
		Start:     start,
		End:       end,
		OutputDir: out,
		Database:  newTestDB(t),
	}

	if _, err := RenderAll(dir, base); err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}

	startTime, endTime, err := database.ParseTimeWindow(base.MaxAge, base.Start, base.End)
	if err != nil {
		t.Fatalf("database.ParseTimeWindow() error = %v", err)
	}
	want := renderer.FormatTimeWindow(startTime, endTime, base.MaxAge)

	indexHTML, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("failed to read index.html: %v", err)
	}
	if !strings.Contains(string(indexHTML), want) {
		t.Errorf("index.html does not contain the formatted time window %q; got:\n%s", want, indexHTML)
	}

	// Guard against the previous bug: the raw, unparsed start/end strings
	// must not appear verbatim, since the per-site pages never show that
	// dangling, unformatted form.
	rawForm := "From " + start + " to " + end
	if strings.Contains(string(indexHTML), rawForm) {
		t.Errorf("index.html shows the raw --start/--end strings %q instead of a parsed, formatted window", rawForm)
	}
}

func TestRenderAllGeneratesTopLevelTopicsAndPerSiteTopics(t *testing.T) {
	feed1A := "https://feed1a.com/rss.xml"
	feed1B := "https://feed1b.com/rss.xml"
	feed2A := "https://feed2a.com/rss.xml"
	feed2B := "https://feed2b.com/rss.xml"

	dir := writeDir(t, map[string]string{
		"site1.opml": opmlWith("Site 1", feed1A, feed1B),
		"site2.opml": opmlWith("Site 2", feed2A, feed2B),
	})
	out := filepath.Join(t.TempDir(), "build")

	dbPath := filepath.Join(t.TempDir(), "topics_test.db")
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	for _, u := range []string{feed1A, feed1B, feed2A, feed2B} {
		if err := db.UpsertFeed(&database.Feed{
			URL:                 u,
			Title:               u,
			LastFetchTime:       now,
			LastSuccessfulFetch: now,
			LatestItemDate:      sql.NullTime{Time: now, Valid: true},
		}); err != nil {
			t.Fatal(err)
		}
	}

	item1A := &database.Item{FeedURL: feed1A, GUID: "1a", Title: "Item 1A", Link: feed1A + "/1", PublishedDate: now}
	item1B := &database.Item{FeedURL: feed1B, GUID: "1b", Title: "Item 1B", Link: feed1B + "/1", PublishedDate: now}
	item2A := &database.Item{FeedURL: feed2A, GUID: "2a", Title: "Item 2A", Link: feed2A + "/1", PublishedDate: now}
	item2B := &database.Item{FeedURL: feed2B, GUID: "2b", Title: "Item 2B", Link: feed2B + "/1", PublishedDate: now}

	for _, item := range []*database.Item{item1A, item1B, item2A, item2B} {
		if err := db.UpsertItem(item); err != nil {
			t.Fatal(err)
		}
	}

	dbItems1A, _ := db.GetItemsForFeed(feed1A, 1, time.Time{}, time.Time{})
	dbItems1B, _ := db.GetItemsForFeed(feed1B, 1, time.Time{}, time.Time{})
	dbItems2A, _ := db.GetItemsForFeed(feed2A, 1, time.Time{}, time.Time{})
	dbItems2B, _ := db.GetItemsForFeed(feed2B, 1, time.Time{}, time.Time{})

	run := &database.TopicRun{
		CreatedAt:    now,
		WindowStart:  now.Add(-24 * time.Hour),
		WindowEnd:    now,
		EmbedModelID: "test-embed",
		LLMModelID:   "test-llm",
	}

	topic1 := &database.Topic{Label: "Topic 1 Feeds", Score: 2.0}
	topic2 := &database.Topic{Label: "Topic 2 Feeds", Score: 2.0}

	topicItems := map[*database.Topic][]int64{
		topic1: {dbItems1A[0].ID, dbItems1B[0].ID},
		topic2: {dbItems2A[0].ID, dbItems2B[0].ID},
	}

	if err := db.InsertTopicRun(t.Context(), run, []*database.Topic{topic1, topic2}, topicItems); err != nil {
		t.Fatal(err)
	}
	db.Close()

	base := &renderer.WorkflowConfig{
		OutputDir: out,
		Database:  dbPath,
		MaxAge:    "24h",
	}

	summary, err := RenderAll(dir, base)
	if err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}
	if summary.HasFailures() {
		t.Fatalf("RenderAll() reported failures")
	}

	// Verify top-level index.html has Trending Topics link
	topIndexHTML, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatalf("failed to read top-level index.html: %v", err)
	}
	if !strings.Contains(string(topIndexHTML), `<a href="topics.html" class="nav-link">Trending</a>`) {
		t.Errorf("top-level index.html missing Trending Topics header link")
	}

	// Verify top-level topics.html contains both topics
	topTopicsHTML, err := os.ReadFile(filepath.Join(out, "topics.html"))
	if err != nil {
		t.Fatalf("failed to read top-level topics.html: %v", err)
	}
	topGot := string(topTopicsHTML)
	if !strings.Contains(topGot, "Topic 1 Feeds") || !strings.Contains(topGot, "Topic 2 Feeds") {
		t.Errorf("top-level topics.html missing topics; got:\n%s", topGot)
	}

	// Verify site1 topics.html contains Topic 1 and not Topic 2
	site1TopicsHTML, err := os.ReadFile(filepath.Join(out, "site1", "topics.html"))
	if err != nil {
		t.Fatalf("failed to read site1/topics.html: %v", err)
	}
	site1Got := string(site1TopicsHTML)
	if !strings.Contains(site1Got, "Topic 1 Feeds") || strings.Contains(site1Got, "Topic 2 Feeds") {
		t.Errorf("site1/topics.html expected Topic 1 Feeds and no Topic 2 Feeds; got:\n%s", site1Got)
	}

	// Verify site2 topics.html contains Topic 2 and not Topic 1
	site2TopicsHTML, err := os.ReadFile(filepath.Join(out, "site2", "topics.html"))
	if err != nil {
		t.Fatalf("failed to read site2/topics.html: %v", err)
	}
	site2Got := string(site2TopicsHTML)
	if !strings.Contains(site2Got, "Topic 2 Feeds") || strings.Contains(site2Got, "Topic 1 Feeds") {
		t.Errorf("site2/topics.html expected Topic 2 Feeds and no Topic 1 Feeds; got:\n%s", site2Got)
	}

	for name, page := range map[string]string{"top-level": topGot, "site1": site1Got, "site2": site2Got} {
		if !strings.Contains(page, `id="thread-`) {
			t.Errorf("%s topics.html has no thread permalink anchors", name)
		}
	}
}

// TestRenderAllLinksSubSitesBackToTopLevelIndex verifies every sub-site page
// (index.html, topics.html, and feeds/*.html) links back to the directory
// index, while the directory index itself carries no redundant back-link.
func TestRenderAllLinksSubSitesBackToTopLevelIndex(t *testing.T) {
	dir := writeDir(t, map[string]string{techOPML: opmlWith("Tech", feedA)})
	out := filepath.Join(t.TempDir(), "build")
	dbPath := newTestDB(t)

	// Seed one item so feedA produces a feeds/<id>.html page.
	db, err := database.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.UpsertFeed(&database.Feed{
		URL:                 feedA,
		Title:               "Feed A",
		LastFetchTime:       now,
		LastSuccessfulFetch: now,
		LatestItemDate:      sql.NullTime{Time: now, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertItem(&database.Item{
		FeedURL:       feedA,
		GUID:          "a1",
		Title:         "Post",
		Link:          feedA + "/1",
		PublishedDate: now.Add(-1 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if _, err := RenderAll(dir, &renderer.WorkflowConfig{
		MaxAge:    maxAge24h,
		OutputDir: out,
		Database:  dbPath,
	}); err != nil {
		t.Fatalf("RenderAll() error = %v", err)
	}

	const backLabel = "All Sites"
	siteIndex, err := os.ReadFile(filepath.Join(out, techSlug, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(siteIndex), `<a href="../index.html" class="nav-link">`+backLabel+`</a>`) {
		t.Errorf("sub-site index.html missing ../index.html %q link", backLabel)
	}

	feedPages, err := filepath.Glob(filepath.Join(out, techSlug, "feeds", "*.html"))
	if err != nil || len(feedPages) == 0 {
		t.Fatalf("expected sub-site feed page, got %v err=%v", feedPages, err)
	}
	for _, fp := range feedPages {
		if strings.HasPrefix(filepath.Base(fp), "page-") {
			continue
		}
		b, err := os.ReadFile(fp)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `<a href="../../index.html" class="nav-link">`+backLabel+`</a>`) {
			t.Errorf("%s missing ../../index.html %q link", fp, backLabel)
		}
	}

	topIndex, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(topIndex), backLabel) {
		t.Errorf("top-level index.html should not contain %q link", backLabel)
	}
}
