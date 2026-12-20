package cmd

import (
	"fmt"
	"time"

	"github.com/lmorchard/feedspool-go/internal/feedlist"
	"github.com/lmorchard/feedspool-go/internal/feedsjson"
	"github.com/spf13/cobra"
)

var (
	exportFormat   string
	exportFilename string
)

// exportFormatJSON is the sidecar format. It is a separate name here rather
// than a feedlist.Format because there is no such format: nothing in feedlist
// parses it back.
const exportFormatJSON = "json"

var exportCmd = &cobra.Command{
	Use:   "export --format [opml|text|json] [filename]",
	Short: "Export database feeds to a feed list file",
	Long: `Export all feeds from the database to a feed list file (OPML, text, or JSON).

For OPML format, includes feed metadata (title, description) when available.
For text format, creates a simple list of URLs with header comments.
For JSON format, writes a machine-readable sidecar of per-feed freshness
(lastPost, lastFetch, errorCount) for other tools to consume. See
docs/feeds-json.md.

Examples:
  feedspool export --format opml feeds.opml
  feedspool export --format text feeds.txt
  feedspool export --format json feeds.json`,
	Args: cobra.ExactArgs(1),
	RunE: runExport,
}

func init() {
	exportCmd.Flags().StringVar(&exportFormat, "format", "", "Feed list format (opml or text) - REQUIRED")
	_ = exportCmd.MarkFlagRequired("format")
	rootCmd.AddCommand(exportCmd)
}

func runExport(_ *cobra.Command, args []string) error {
	exportFilename = args[0]
	cfg := GetConfig()

	// JSON is a sidecar of freshness, not a feed list: it is written straight to
	// the destination and shares none of feedlist's machinery. Branch before
	// touching feedlist so the format stays valid without one.
	if exportFormat == exportFormatJSON {
		return runExportJSON(exportFilename)
	}

	// Validate format
	var feedFormat feedlist.Format
	switch exportFormat {
	case string(feedlist.FormatOPML):
		feedFormat = feedlist.FormatOPML
	case string(feedlist.FormatText):
		feedFormat = feedlist.FormatText
	default:
		return fmt.Errorf("unsupported format: %s (must be 'opml', 'text', or 'json')", exportFormat)
	}

	// Connect to database
	db, err := openDatabase(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	// Get all feeds from database
	feeds, err := db.GetAllFeeds()
	if err != nil {
		return fmt.Errorf("failed to get feeds from database: %w", err)
	}

	if len(feeds) == 0 {
		fmt.Printf("Warning: No feeds found in database\n")
		return nil
	}

	// Create new feed list of specified format
	list := feedlist.NewFeedList(feedFormat)

	// Add all feeds and any metadata supported by the target format.
	for _, feed := range feeds {
		if err := list.AddFeed(feedlist.Feed{
			URL:            feed.URL,
			UserAgent:      feed.UserAgent,
			Type:           feed.Type,
			ScrapeSelector: feed.ScrapeSelector,
		}); err != nil {
			return fmt.Errorf("failed to add URL %s to feed list: %w", feed.URL, err)
		}
	}

	// Save to specified filename
	if err := list.Save(exportFilename); err != nil {
		return fmt.Errorf("failed to save feed list: %w", err)
	}

	fmt.Printf("Exported %d feeds to %s (%s format)\n", len(feeds), exportFilename, exportFormat)

	return nil
}

// runExportJSON writes the freshness sidecar. It opens its own database handle
// because the caller branches before the feedlist path opens one.
func runExportJSON(filename string) error {
	db, err := openDatabase(GetConfig().Database)
	if err != nil {
		return err
	}
	defer db.Close()

	feeds, err := db.GetAllFeeds()
	if err != nil {
		return fmt.Errorf("failed to get feeds from database: %w", err)
	}
	if len(feeds) == 0 {
		return fmt.Errorf("no feeds found in database; refusing to write an empty sidecar to %s", filename)
	}

	doc := feedsjson.Build(feeds, time.Now())
	if err := feedsjson.Write(filename, doc); err != nil {
		return err
	}

	fmt.Printf("Exported %d feeds to %s (%s format, generated %s)\n",
		doc.FeedCount, filename, exportFormatJSON, doc.GeneratedAt)

	return nil
}
