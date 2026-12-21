// Package feedsjson writes a machine-readable sidecar of per-feed freshness
// for other tools to consume.
//
// This is the producer half of an optional integration. feedspool knows when
// each feed last published and whether it is healthy; a consumer such as
// linkding-to-opml can use that to sort a published blogroll by recency. The
// dependency runs one way only: nothing in feedspool reads the sidecar back,
// and nothing breaks when no consumer exists or the file goes stale.
package feedsjson

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lmorchard/feedspool-go/internal/database"
)

// FormatVersion is the schema version of the sidecar. A consumer that does not
// recognize the version should ignore the file rather than guess at its shape.
const FormatVersion = 1

// DefaultFilename is the conventional name of the sidecar.
const DefaultFilename = "feeds.json"

// Permissions for the sidecar and its directory. The file mode is load-bearing
// rather than incidental -- readers live in another container -- so it is named
// here instead of left as a bare literal.
const (
	dirPerm  = 0o755
	filePerm = 0o644
)

// Entry is one feed's freshness. Timestamps are RFC3339 UTC; empty means the
// value was never recorded, which a consumer must treat as "unknown" rather
// than as an epoch.
type Entry struct {
	Title string `json:"title,omitempty"`
	// LastPost is when the feed last published: its newest item date, falling
	// back to the feed's own updated stamp, capped at generation time.
	LastPost  string `json:"lastPost,omitempty"`
	LastFetch string `json:"lastFetch,omitempty"`
	// ErrorCount is consecutive fetch failures. Non-zero means the feed is
	// having trouble, not necessarily that it is dead.
	ErrorCount int `json:"errorCount"`
}

// Document is the whole sidecar, keyed by feed URL.
type Document struct {
	FormatVersion int `json:"formatVersion"`
	// GeneratedAt lets a consumer judge staleness, and is what makes a cached
	// copy safe to fall back to.
	GeneratedAt string `json:"generatedAt"`
	FeedCount   int    `json:"feedCount"`
	// Feeds is keyed by feed URL, matching the xmlUrl an OPML consumer already
	// has in hand. A map also marshals with sorted keys, so output is
	// deterministic and diffs cleanly.
	Feeds map[string]Entry `json:"feeds"`
}

// Build renders the sidecar from feeds. now is injected rather than read from
// the clock so the result is testable.
func Build(feeds []*database.Feed, now time.Time) *Document {
	doc := &Document{
		FormatVersion: FormatVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		Feeds:         make(map[string]Entry, len(feeds)),
	}
	for _, feed := range feeds {
		if feed == nil || feed.URL == "" {
			continue
		}
		doc.Feeds[feed.URL] = Entry{
			Title:      feed.Title,
			LastPost:   lastPost(feed, now),
			LastFetch:  stamp(feed.LastSuccessfulFetch),
			ErrorCount: feed.ErrorCount,
		}
	}
	doc.FeedCount = len(doc.Feeds)
	return doc
}

// lastPost is the newest item date, falling back to the feed's updated stamp,
// capped at now.
//
// The cap is not cosmetic. Real feeds carry item dates in the future -- one in
// this spool was dated years ahead -- and an uncapped value would pin such a
// feed to the top of a "recently updated" list permanently. The same guard
// exists in the feed listing query for the same reason.
func lastPost(feed *database.Feed, now time.Time) string {
	var stamp time.Time
	switch {
	case feed.LatestItemDate.Valid && !feed.LatestItemDate.Time.IsZero():
		stamp = feed.LatestItemDate.Time
	case !feed.LastUpdated.IsZero():
		stamp = feed.LastUpdated
	default:
		return ""
	}
	if stamp.After(now) {
		stamp = now
	}
	return stamp.UTC().Format(time.RFC3339)
}

func stamp(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// Write writes the document atomically and world-readable.
//
// Both properties matter to a consumer:
//
//   - Atomic: the file is read by another process on a schedule. A half-written
//     sidecar parsed at the wrong moment is a corrupt one, and temp-then-rename
//     means a reader sees either the whole old file or the whole new one.
//   - World-readable: os.CreateTemp creates its file 0600 regardless of umask.
//     Writing straight to the destination would leave a file that a different
//     container or a static server cannot open, and the failure surfaces as an
//     empty read, not as an error here.
func Write(path string, doc *Document) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	payload, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal feeds json: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".feeds-json-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	// Cleared on success so the deferred cleanup does not delete the renamed
	// file by way of a path that no longer exists.
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, filePerm); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpPath, path, err)
	}
	committed = true

	return nil
}
