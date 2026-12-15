package config

import "testing"

// Repeated literals are constants so the test reads as a table and goconst
// stays quiet.
const (
	testSortRecency = "recency"
	testAge30d      = "30d"
	testAge180d     = "180d"
	keySort         = "sort"
	keyMaxFeedAge   = "max_feed_age"
)

// TestSiteOverrides checks the render.sites map is read defensively.
//
// This is the piece that fails silently if it regresses: a per-site setting
// that stops parsing does not error, it just means "inherit the global value",
// which looks exactly like the feature quietly not working.
func TestSiteOverrides(t *testing.T) {
	raw := map[string]any{
		"youtube": map[string]any{
			keySort:       testSortRecency,
			keyMaxFeedAge: testAge30d,
		},
		"main": map[string]any{
			keyMaxFeedAge: testAge180d,
		},
		// A malformed block must be skipped, not panic or half-populate.
		"broken": "not-a-map",
		// A block with a non-string value keeps the zero value (inherit).
		"partial": map[string]any{"sort": 42},
	}

	got := siteOverrides(raw)

	if got["youtube"].Sort != testSortRecency {
		t.Errorf("youtube sort = %q, want %s", got["youtube"].Sort, testSortRecency)
	}
	if got["youtube"].MaxFeedAge != testAge30d {
		t.Errorf("youtube max_feed_age = %q, want %s", got["youtube"].MaxFeedAge, testAge30d)
	}
	// A site may set only one field; the other must stay empty so it inherits.
	if got["main"].Sort != "" {
		t.Errorf("main sort = %q, want empty (inherit)", got["main"].Sort)
	}
	if got["main"].MaxFeedAge != testAge180d {
		t.Errorf("main max_feed_age = %q, want %s", got["main"].MaxFeedAge, testAge180d)
	}
	if _, ok := got["broken"]; ok {
		t.Error("malformed site block was not skipped")
	}
	if got["partial"].Sort != "" {
		t.Errorf("non-string sort = %q, want empty (inherit)", got["partial"].Sort)
	}
}

func TestSiteOverridesEmpty(t *testing.T) {
	// No render.sites block at all must yield nil, not an empty map, so the
	// renderer's lookup short-circuits.
	if got := siteOverrides(nil); got != nil {
		t.Errorf("siteOverrides(nil) = %v, want nil", got)
	}
}
