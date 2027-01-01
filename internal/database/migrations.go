package database

import (
	"database/sql"
	"fmt"

	"github.com/sirupsen/logrus"
)

const (
	// Migration version constants.
	migrationVersion1   = 1  // Initial schema (handled by InitSchema)
	migrationVersion2   = 2  // Add latest_item_date column to feeds
	migrationVersion3   = 3  // Add url_metadata table
	migrationVersion4   = 4  // Add first_seen column to items
	migrationVersion5   = 5  // Add user_agent column to feeds
	migrationVersion6   = 6  // Add item_annotations table
	migrationVersion7   = 7  // Add discovery-time query index
	migrationVersion8   = 8  // Add feed parser type and scrape selector
	migrationVersion9   = 9  // Add effective-date query index
	migrationVersion10  = 10 // Deduplicate annotations and enforce uniqueness
	migrationVersion11  = 11 // Add derived item text and the FTS5 search index
	migrationVersion12  = 12 // Add per-item, per-model vector embeddings
	migrationVersion13  = 13 // Add topic clustering tables
	migrationVersion14  = 14 // Add topic threads and per-topic lineage
	migrationVersion15  = 15 // Normalize feed and metadata timestamps
	migrationVersion16  = 16 // Record the non-responsive verdict on feeds
	maxMigrationVersion = migrationVersion16
)

// migrationDescriptions names what each migration does, for the announcement a
// user sees before it runs. Keep in step with the version constants above.
//
// A function rather than a package variable, matching getMigrations below: the
// map would otherwise be mutable global state, which gochecknoglobals rejects
// outside cmd/.
func migrationDescriptions() map[int]string {
	return map[int]string{
		migrationVersion2:  "add latest_item_date to feeds",
		migrationVersion3:  "add the url_metadata table",
		migrationVersion4:  "add first_seen to items and backfill it",
		migrationVersion5:  "add user_agent to feeds",
		migrationVersion6:  "add the item_annotations table",
		migrationVersion7:  "add the discovery-time query index",
		migrationVersion8:  "add feed parser type and scrape selector",
		migrationVersion9:  "normalize item timestamps and add the effective-date indexes",
		migrationVersion10: "deduplicate annotations and enforce uniqueness",
		migrationVersion11: "derive item text and build the full-text search index",
		migrationVersion12: "add the item_embeddings table",
		migrationVersion13: "add topic clustering tables",
		migrationVersion14: "add topic thread lineage tables and assign threads to existing topics",
		migrationVersion15: "normalize feed and link metadata timestamps",
		migrationVersion16: "record when a feed was flagged non-responsive",
	}
}

// getMigrations returns the database migration scripts.
//
//nolint:funlen // It is a map of strings, length is expected
func getMigrations() map[int]string {
	return map[int]string{
		// Migration 1 is handled by InitSchema, not listed here
		migrationVersion2: `ALTER TABLE feeds ADD COLUMN latest_item_date DATETIME;`,
		migrationVersion3: `CREATE TABLE IF NOT EXISTS url_metadata (
			url TEXT PRIMARY KEY,
			title TEXT,
			description TEXT,
			image_url TEXT,
			favicon_url TEXT,
			metadata JSON,
			last_fetch_at DATETIME,
			fetch_status_code INTEGER,
			fetch_error TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_url_metadata_url ON url_metadata(url);
		CREATE TRIGGER IF NOT EXISTS update_url_metadata_updated_at
		AFTER UPDATE ON url_metadata
		BEGIN
			UPDATE url_metadata SET updated_at = CURRENT_TIMESTAMP WHERE url = NEW.url;
		END;`,
		migrationVersion4: `ALTER TABLE items ADD COLUMN first_seen DATETIME;`,
		migrationVersion5: `ALTER TABLE feeds ADD COLUMN user_agent TEXT NOT NULL DEFAULT '';`,
		migrationVersion6: `CREATE TABLE IF NOT EXISTS item_annotations (
			feed_url   TEXT NOT NULL,
			item_guid  TEXT NOT NULL,
			kind       TEXT NOT NULL,
			value      TEXT,
			actor      TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (feed_url, item_guid) REFERENCES items(feed_url, guid) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_item_annotations_lookup ON item_annotations(feed_url, item_guid, kind);
		CREATE INDEX IF NOT EXISTS idx_item_annotations_kind   ON item_annotations(kind, created_at);`,
		migrationVersion7: fmt.Sprintf(
			"CREATE INDEX IF NOT EXISTS idx_items_discovery_time ON items(%s);",
			discoveryTimeExpression,
		),
		migrationVersion8: `ALTER TABLE feeds ADD COLUMN type TEXT NOT NULL DEFAULT 'rss';
		ALTER TABLE feeds ADD COLUMN scrape_selector TEXT NOT NULL DEFAULT '';`,
		migrationVersion9: fmt.Sprintf(
			`CREATE INDEX IF NOT EXISTS idx_items_effective_date ON items(%[1]s);
			CREATE INDEX IF NOT EXISTS idx_items_feed_effective_date ON items(feed_url, %[1]s);`,
			effectiveDateExpression,
		),
		// COALESCE(value, '') is load-bearing: SQLite treats NULLs as distinct
		// in a unique index, so ('feed', 'guid', 'seen', NULL) would never
		// conflict with itself and duplicate "seen" rows would still be possible.
		migrationVersion10: `DELETE FROM item_annotations
		WHERE rowid NOT IN (
			SELECT rowid FROM (
				SELECT rowid,
					ROW_NUMBER() OVER (
						PARTITION BY feed_url, item_guid, kind, COALESCE(value, '')
						ORDER BY created_at ASC, rowid ASC
					) AS row_rank
				FROM item_annotations
			)
			WHERE row_rank = 1
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_item_annotations_unique
			ON item_annotations(feed_url, item_guid, kind, COALESCE(value, ''));`,
		// This DDL is deliberately identical to the tail of schema.sql, the same
		// arrangement item_annotations has with migration 6: a fresh database gets
		// it from the schema and an existing one gets it from here, and both end
		// up in the same place. IF NOT EXISTS throughout keeps re-running it free,
		// which is what lets an interrupted migration 11 simply start over.
		//
		// items_fts is an external-content index: it stores the terms and reads
		// column values back out of item_text. That is why a 'delete' command has
		// to carry the OLD values -- once item_text holds the new text, the old
		// terms cannot be recovered from anywhere.
		migrationVersion11: `CREATE TABLE IF NOT EXISTS item_text (
			item_id           INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
			title             TEXT NOT NULL DEFAULT '',
			summary           TEXT NOT NULL DEFAULT '',
			body              TEXT NOT NULL DEFAULT '',
			source_hash       TEXT NOT NULL,
			generator         TEXT NOT NULL,
			generator_version INTEGER NOT NULL,
			computed_at       DATETIME NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_item_text_generator
			ON item_text(generator, generator_version);

		CREATE VIRTUAL TABLE IF NOT EXISTS items_fts USING fts5(
			title, summary, body,
			content='item_text', content_rowid='item_id',
			tokenize="porter unicode61 remove_diacritics 2"
		);

		CREATE TRIGGER IF NOT EXISTS item_text_ai AFTER INSERT ON item_text BEGIN
			INSERT INTO items_fts(rowid, title, summary, body)
			VALUES (new.item_id, new.title, new.summary, new.body);
		END;
		CREATE TRIGGER IF NOT EXISTS item_text_ad AFTER DELETE ON item_text BEGIN
			INSERT INTO items_fts(items_fts, rowid, title, summary, body)
			VALUES ('delete', old.item_id, old.title, old.summary, old.body);
		END;
		CREATE TRIGGER IF NOT EXISTS item_text_au AFTER UPDATE ON item_text BEGIN
			INSERT INTO items_fts(items_fts, rowid, title, summary, body)
			VALUES ('delete', old.item_id, old.title, old.summary, old.body);
			INSERT INTO items_fts(rowid, title, summary, body)
			VALUES (new.item_id, new.title, new.summary, new.body);
		END;`,

		migrationVersion12: migration12DDL,
		migrationVersion13: `CREATE TABLE IF NOT EXISTS topic_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			window_start DATETIME NOT NULL,
			window_end DATETIME NOT NULL,
			embed_model_id TEXT NOT NULL,
			llm_model_id TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS topics (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id INTEGER NOT NULL REFERENCES topic_runs(id) ON DELETE CASCADE,
			label TEXT NOT NULL,
			score REAL NOT NULL
		);

		CREATE TABLE IF NOT EXISTS topic_items (
			topic_id INTEGER NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
			item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
			PRIMARY KEY (topic_id, item_id)
		);`,
		migrationVersion14: migration14DDL,
		// Migration 15 is purely procedural: it rewrites timestamps with
		// parseDatabaseTime, which SQL cannot express. The entry exists because
		// RunMigrations treats a version missing from this map as an error, and
		// the empty string is what its applySpecificMigration case consumes.
		migrationVersion15: "",
		migrationVersion16: `ALTER TABLE feeds ADD COLUMN non_responsive_at DATETIME;`,
	}
}

// migration12DDL lives outside getMigrations because inlining it pushed that
// function past the funlen limit, and the explanation below is worth more than
// the inlining.
//
// Identical to the tail of schema.sql, the same arrangement item_text has with
// migration 11: a fresh database gets this from the schema, an existing one
// from here, and both end up in the same place.
// TestMigration12MatchesSchemaFile compares the two so they cannot drift.
//
// This migration creates the table and STOPS. Unlike migration 11 it must not
// backfill: embedding needs network access and a configured provider, and
// IsInitialized runs migrations -- so a backfilling migration 12 would turn
// every `serve` startup into a network operation. Backfill is explicit, via
// `feedspool embed`. TestMigration12DoesNotEmbed enforces that.
//
// The primary key is composite because comparing two embedding models needs
// both answers for the same item at once, and because the models disagree on
// vector width (768 for nomic-embed-text, 1024 for qwen3-embedding), so one
// fixed-width row could not hold both.
//
// No index for the date window: migration 9 already indexes
// julianday(COALESCE(published_date, first_seen)), and the embed work
// predicate reuses that expression verbatim so the index applies -- an
// expression index only applies on a textual match.
const migration12DDL = `CREATE TABLE IF NOT EXISTS item_embeddings (
			item_id           INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
			model_id          TEXT    NOT NULL,
			dims              INTEGER NOT NULL,
			vector            BLOB    NOT NULL,
			source_hash       TEXT    NOT NULL,
			generator_version INTEGER NOT NULL,
			computed_at       DATETIME NOT NULL,
			PRIMARY KEY (item_id, model_id)
		);
		CREATE INDEX IF NOT EXISTS idx_item_embeddings_model
			ON item_embeddings(model_id, item_id);`

// RunMigrations applies any pending database migrations.
func (db *DB) RunMigrations() error {
	// Ensure schema_migrations table exists
	if _, err := db.conn.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		return fmt.Errorf("failed to create migrations table: %w", err)
	}

	currentVersion, err := db.GetMigrationVersion()
	if err != nil {
		return fmt.Errorf("failed to get migration version: %w", err)
	}

	migrations := getMigrations()

	// If this is an existing database (currentVersion = 0) with tables, record initial schema version
	if currentVersion == 0 {
		var feedsTableExists int
		err := db.conn.QueryRow(
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='feeds'",
		).Scan(&feedsTableExists)
		if err == nil && feedsTableExists > 0 {
			// Record version 1 as applied for existing databases
			logrus.Info("Existing database detected, marking initial schema as version 1")
			if _, err := db.conn.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion1); err != nil {
				return fmt.Errorf("failed to record initial schema version: %w", err)
			}
			currentVersion = migrationVersion1
		}
	}

	// Check if any migrations are needed
	if currentVersion >= maxMigrationVersion {
		return nil // No migrations needed
	}

	logrus.Infof("Checking for database migrations (current version: %d)", currentVersion)

	appliedCount := 0
	for version := currentVersion + 1; version <= maxMigrationVersion; version++ {
		if _, exists := migrations[version]; exists {
			logrus.Infof("Applying migration %d", version)
			db.announceMigration(version)
			if err := db.applySpecificMigration(version); err != nil {
				return err
			}
			appliedCount++
		} else {
			// Migration doesn't exist - this is an error
			return fmt.Errorf("unknown migration version: %d", version)
		}
	}

	if appliedCount > 0 {
		logrus.Infof("Successfully applied %d migration(s)", appliedCount)
	}

	return nil
}

// applySpecificMigration handles specific migrations with custom logic.
func (db *DB) applySpecificMigration(version int) error {
	switch version {
	case migrationVersion2:
		return db.applyMigration2()
	case migrationVersion3:
		return db.applyMigration3()
	case migrationVersion4:
		return db.applyMigration4()
	case migrationVersion5:
		return db.applyMigration5()
	case migrationVersion6:
		return db.applyMigration6()
	case migrationVersion8:
		return db.applyMigration8()
	case migrationVersion9:
		return db.applyMigration9()
	case migrationVersion10:
		return db.applyMigration10()
	case migrationVersion11:
		return db.applyMigration11()
	case migrationVersion14:
		return db.applyMigration14()
	case migrationVersion15:
		return db.applyMigration15()
	case migrationVersion16:
		return db.applyMigration16()
	default:
		// For any new migrations, just apply them directly
		migrations := getMigrations()
		if migration, exists := migrations[version]; exists {
			return db.ApplyMigration(version, migration)
		}
		return fmt.Errorf("unknown migration version: %d", version)
	}
}

// applyMigration2 adds the latest_item_date column to feeds table.
func (db *DB) applyMigration2() error {
	// Check if latest_item_date column already exists
	var colCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM pragma_table_info('feeds')
		WHERE name = 'latest_item_date'
	`).Scan(&colCount)
	if err != nil {
		return fmt.Errorf("failed to check column existence: %w", err)
	}

	if colCount == 0 {
		// Column doesn't exist, add it
		migrations := getMigrations()
		return db.ApplyMigration(migrationVersion2, migrations[migrationVersion2])
	}

	// Column exists, just record the migration
	_, err = db.conn.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion2)
	if err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion2, err)
	}
	return nil
}

// applyMigration3 adds the url_metadata table.
func (db *DB) applyMigration3() error {
	// Check if url_metadata table already exists
	var tableCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM sqlite_master
		WHERE type='table' AND name='url_metadata'
	`).Scan(&tableCount)
	if err != nil {
		return fmt.Errorf("failed to check table existence: %w", err)
	}

	// Apply migration regardless, as it uses IF NOT EXISTS
	migrations := getMigrations()
	return db.ApplyMigration(migrationVersion3, migrations[migrationVersion3])
}

// applyMigration4 adds the first_seen column to items table and backfills data.
func (db *DB) applyMigration4() error {
	// Check if first_seen column already exists
	var colCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM pragma_table_info('items')
		WHERE name = 'first_seen'
	`).Scan(&colCount)
	if err != nil {
		return fmt.Errorf("failed to check column existence: %w", err)
	}

	if colCount == 0 {
		return db.applyMigration4WithBackfill()
	}

	// Column exists, just record the migration
	_, err = db.conn.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion4)
	if err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion4, err)
	}
	return nil
}

// applyMigration4WithBackfill adds the first_seen column and backfills existing data.
func (db *DB) applyMigration4WithBackfill() error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer rollbackUnlessDone(tx, "the first_seen backfill")

	// Add the column
	migrations := getMigrations()
	if _, err := tx.Exec(migrations[migrationVersion4]); err != nil {
		return fmt.Errorf("failed to add first_seen column: %w", err)
	}

	// Backfill first_seen for existing items
	logrus.Info("Backfilling first_seen timestamps for existing items...")
	backfillSQL := fmt.Sprintf(`
		UPDATE items SET first_seen =
			CASE
				WHEN published_date > datetime('now') THEN datetime('now')
				WHEN published_date < datetime('%s') THEN datetime('%s')
				ELSE published_date
			END
		WHERE first_seen IS NULL
	`, MinReasonableItemDate, MinReasonableItemDate)
	if _, err = tx.Exec(backfillSQL); err != nil {
		return fmt.Errorf("failed to backfill first_seen: %w", err)
	}

	// Update feeds.latest_item_date based on max first_seen
	logrus.Info("Updating feeds.latest_item_date based on item first_seen timestamps...")
	_, err = tx.Exec(`
		UPDATE feeds
		SET latest_item_date = (
			SELECT MAX(first_seen)
			FROM items
			WHERE items.feed_url = feeds.url
		)
	`)
	if err != nil {
		return fmt.Errorf("failed to update feed latest_item_date: %w", err)
	}

	// Record the migration
	if _, err := tx.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion4); err != nil {
		return fmt.Errorf("failed to record migration: %w", err)
	}

	// Commit the transaction
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration: %w", err)
	}
	return nil
}

// applyMigration5 adds the user_agent column to feeds table.
func (db *DB) applyMigration5() error {
	// Check if user_agent column already exists
	var colCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM pragma_table_info('feeds')
		WHERE name = 'user_agent'
	`).Scan(&colCount)
	if err != nil {
		return fmt.Errorf("failed to check column existence: %w", err)
	}

	if colCount == 0 {
		migrations := getMigrations()
		return db.ApplyMigration(migrationVersion5, migrations[migrationVersion5])
	}

	// Column exists, just record the migration
	_, err = db.conn.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion5)
	if err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion5, err)
	}
	return nil
}

// applyMigration16 adds the non_responsive_at column to feeds table. SQLite
// has no ALTER TABLE ADD COLUMN IF NOT EXISTS, so the existence check follows
// the pattern applyMigration5 uses: a fresh database whose schema.sql already
// carries the column records the migration without re-running the ALTER.
func (db *DB) applyMigration16() error {
	var colCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM pragma_table_info('feeds')
		WHERE name = 'non_responsive_at'
	`).Scan(&colCount)
	if err != nil {
		return fmt.Errorf("failed to check column existence: %w", err)
	}

	if colCount == 0 {
		migrations := getMigrations()
		return db.ApplyMigration(migrationVersion16, migrations[migrationVersion16])
	}

	_, err = db.conn.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion16)
	if err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion16, err)
	}
	return nil
}

// applyMigration6 adds the item_annotations table.
func (db *DB) applyMigration6() error {
	// Check if item_annotations table already exists
	var tableCount int
	err := db.conn.QueryRow(`
		SELECT COUNT(*) FROM sqlite_master
		WHERE type='table' AND name='item_annotations'
	`).Scan(&tableCount)
	if err != nil {
		return fmt.Errorf("failed to check table existence: %w", err)
	}

	migrations := getMigrations()
	return db.ApplyMigration(migrationVersion6, migrations[migrationVersion6])
}

// applyMigration8 adds feed parser configuration columns.
func (db *DB) applyMigration8() error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin migration %d: %w", migrationVersion8, err)
	}
	defer rollbackUnlessDone(tx, "migration 8")

	columns := []struct {
		name string
		sql  string
	}{
		{name: "type", sql: `ALTER TABLE feeds ADD COLUMN type TEXT NOT NULL DEFAULT 'rss'`},
		{name: "scrape_selector", sql: `ALTER TABLE feeds ADD COLUMN scrape_selector TEXT NOT NULL DEFAULT ''`},
	}
	for _, column := range columns {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('feeds') WHERE name = ?`, column.name).
			Scan(&count); err != nil {
			return fmt.Errorf("failed to check %s column: %w", column.name, err)
		}
		if count == 0 {
			if _, err := tx.Exec(column.sql); err != nil {
				return fmt.Errorf("failed to add %s column: %w", column.name, err)
			}
		}
	}

	if _, err := tx.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion8); err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion8, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration %d: %w", migrationVersion8, err)
	}
	return nil
}

// applyMigration9 normalizes legacy item timestamps before indexing chronological queries.
func (db *DB) applyMigration9() error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin migration %d: %w", migrationVersion9, err)
	}
	defer rollbackUnlessDone(tx, "migration 9")

	type itemTimestamps struct {
		rowID         int64
		publishedDate interface{}
		firstSeen     interface{}
	}
	rows, err := tx.Query(`SELECT rowid, published_date, first_seen FROM items`)
	if err != nil {
		return fmt.Errorf("failed to read item timestamps: %w", err)
	}
	defer rows.Close()
	var records []itemTimestamps
	for rows.Next() {
		var record itemTimestamps
		if err := rows.Scan(&record.rowID, &record.publishedDate, &record.firstSeen); err != nil {
			return fmt.Errorf("failed to scan item timestamps: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to iterate item timestamps: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("failed to close item timestamp rows: %w", err)
	}

	for _, record := range records {
		publishedDate := normalizedMigrationTime(record.publishedDate)
		firstSeen := normalizedMigrationTime(record.firstSeen)
		if _, err := tx.Exec(
			`UPDATE items SET published_date = ?, first_seen = ? WHERE rowid = ?`,
			publishedDate, firstSeen, record.rowID,
		); err != nil {
			return fmt.Errorf("failed to normalize item timestamps: %w", err)
		}
	}

	migration := getMigrations()[migrationVersion9]
	if _, err := tx.Exec(migration); err != nil {
		return fmt.Errorf("failed to create effective-date indexes: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion9); err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion9, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration %d: %w", migrationVersion9, err)
	}
	return nil
}

func normalizedMigrationTime(value interface{}) interface{} {
	if value == nil {
		return nil
	}
	timestamp, err := parseDatabaseTime(value)
	if err != nil {
		return value
	}
	return formatDatabaseTime(timestamp)
}

// applyMigration10 removes duplicate annotations and adds the uniqueness index
// that keeps them from coming back.
//
// AddAnnotation was a bare INSERT against a table with no unique constraint, so
// running "feedspool mark-seen <link>" twice wrote two rows. The dedupe keeps
// the earliest row per group so a "first seen" reading stays honest, breaking
// ties on rowid because CURRENT_TIMESTAMP only has one-second resolution.
func (db *DB) applyMigration10() error {
	migrations := getMigrations()
	return db.ApplyMigration(migrationVersion10, migrations[migrationVersion10])
}

// applyMigration11 adds the derived item_text table, the items_fts index, and
// the triggers that maintain it, then indexes whatever is already on disk.
//
// The three stages are deliberately not one transaction. The version is
// recorded last, so it means "fully indexed": if the backfill is interrupted,
// the version stays unbumped, the next run re-applies the idempotent DDL, and
// the backfill picks up from the batches it already committed. Bumping the
// version first would mark a half-indexed database as done and search would
// silently miss those items forever.
func (db *DB) applyMigration11() error {
	if err := db.applyMigration11Schema(); err != nil {
		return err
	}

	logrus.Info("Building the full-text search index; this may take a while on a large spool")
	if err := db.ReindexItemText(false, db.migrationBackfillProgress()); err != nil {
		return fmt.Errorf("failed to build the full-text search index: %w", err)
	}

	// Its own implicit transaction, entered only once the index is complete.
	//
	// OR IGNORE, unlike every other migration here: IsInitialized runs
	// migrations, so a running `serve` and a cron `fetch` can both enter this
	// backfill on the first post-upgrade open, and this one's window is tens of
	// seconds rather than a single fast transaction. Both do the work
	// idempotently -- SQLite serializes the writes and the upserts are
	// content-identical -- so the loser has nothing left to do but record the
	// version, and a UNIQUE violation there would fail a migration that in fact
	// succeeded.
	if _, err := db.conn.Exec(
		"INSERT OR IGNORE INTO schema_migrations (version) VALUES (?)", migrationVersion11,
	); err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion11, err)
	}
	return nil
}

// applyMigration11Schema creates the search schema in its own transaction.
func (db *DB) applyMigration11Schema() error {
	return db.applyMigrationSchemaStage(migrationVersion11, getMigrations()[migrationVersion11])
}

// applyMigrationSchemaStage runs a migration's DDL in its own transaction
// without recording the version -- for migrations that follow the DDL with a
// backfill and record the version only once that is complete.
func (db *DB) applyMigrationSchemaStage(version int, ddl string) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin migration %d: %w", version, err)
	}
	defer rollbackUnlessDone(tx, fmt.Sprintf("migration %d's schema stage", version))

	if _, err := tx.Exec(ddl); err != nil {
		return fmt.Errorf("failed to apply migration %d schema: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration %d schema: %w", version, err)
	}
	return nil
}

// migration14DDL is pure CREATE IF NOT EXISTS, so it is idempotent and its
// sqlite_master text matches schema.sql (TestMigration14MatchesSchemaFile).
//
// Lineage is a 1:1 side table rather than new columns on topics because ALTER
// TABLE ADD COLUMN is neither idempotent nor text-stable against an inline
// CREATE, and a fresh database runs schema.sql and then every migration.
//
// topic_threads has no foreign key to runs on purpose: a thread outlives the
// runs that created it, and purge removes a thread only once no lineage row
// points at it. topic_lineage cascades from topics, so a purged run takes its
// lineage rows with it the same way it takes topic_items.
const migration14DDL = `CREATE TABLE IF NOT EXISTS topic_threads (
			id            INTEGER PRIMARY KEY AUTOINCREMENT,
			first_seen_at DATETIME NOT NULL,
			last_seen_at  DATETIME NOT NULL,
			label         TEXT     NOT NULL,
			labeled_at    DATETIME NOT NULL
		);
		CREATE TABLE IF NOT EXISTS topic_lineage (
			topic_id     INTEGER PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
			thread_id    INTEGER NOT NULL REFERENCES topic_threads(id),
			set_hash     TEXT    NOT NULL,
			label_source TEXT    NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_topic_lineage_thread ON topic_lineage(thread_id);
		CREATE INDEX IF NOT EXISTS idx_topic_lineage_hash   ON topic_lineage(set_hash);`

// applyMigration15 rewrites feed and link-metadata timestamps to RFC3339Nano.
//
// This is migration 9 applied to the columns it left behind. Those repositories
// bound raw time.Time values, so database/sql wrote them with time.String()
// ("2006-01-02 15:04:05.999999999 -0700 MST"), which julianday() returns NULL
// for. Every date comparison and ORDER BY on those columns has therefore been
// comparing strings -- see issue #85.
//
// Two layouts show up in practice beyond Go's default:
//   - url_metadata rows written from a bare time.Now() carry a monotonic clock
//     suffix ("... +0000 UTC m=+11.418920879"). parseDatabaseTime already
//     strips it, and the wall-clock instant is what remains.
//   - Rows written before the column existed hold the zero time spelled out as
//     0001-01-01. Those become NULL, matching what databaseTime now writes.
//
// Rows that fail to parse are left untouched and counted, following migration
// 9: a value this package cannot read is more likely a layout nobody documented
// than a value safe to discard.
func (db *DB) applyMigration15() error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin migration %d: %w", migrationVersion15, err)
	}
	defer rollbackUnlessDone(tx, "migration 15")

	targets := []migrationTimeColumn{
		{table: tableFeeds, column: "last_updated"},
		{table: tableFeeds, column: "last_fetch_time"},
		{table: tableFeeds, column: "last_successful_fetch"},
		{table: tableFeeds, column: "latest_item_date"},
		{table: tableURLMetadata, column: "last_fetch_at"},
	}

	for _, target := range targets {
		exists, err := columnExists(tx, target)
		if err != nil {
			return err
		}
		if !exists {
			// A database old enough to predate this column reaches migration 15
			// only after the migration that adds it, but a test fixture built
			// from a partial legacy schema may never have it at all. Skipping
			// keeps the migration additive rather than fatal.
			logrus.Debugf("Migration %d: %s.%s does not exist, skipping",
				migrationVersion15, target.table, target.column)
			continue
		}
		unparseable, err := normalizeColumnTimestamps(tx, target)
		if err != nil {
			return err
		}
		if unparseable > 0 {
			logrus.Warnf("Migration %d: left %d unparseable %s.%s value(s) unchanged",
				migrationVersion15, unparseable, target.table, target.column)
		}
	}

	if _, err := tx.Exec("INSERT INTO schema_migrations (version) VALUES (?)", migrationVersion15); err != nil {
		return fmt.Errorf("failed to record migration %d: %w", migrationVersion15, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit migration %d: %w", migrationVersion15, err)
	}
	return nil
}

// migrationTimeColumn names one DATETIME column to rewrite.
type migrationTimeColumn struct {
	table  string
	column string
}

// Table names this migration touches.
const (
	tableFeeds       = "feeds"
	tableURLMetadata = "url_metadata"
)

// columnExists reports whether a target column is present in its table.
func columnExists(tx *sql.Tx, target migrationTimeColumn) (bool, error) {
	var count int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`,
		target.table, target.column,
	).Scan(&count); err != nil {
		return false, fmt.Errorf("failed to inspect %s.%s: %w", target.table, target.column, err)
	}
	return count > 0, nil
}

// normalizeColumnTimestamps rewrites one column in place and reports how many
// values it could not parse. Table and column names are package constants
// rather than user input, and SQL cannot parameterize an identifier.
func normalizeColumnTimestamps(tx *sql.Tx, target migrationTimeColumn) (int, error) {
	selectQuery := fmt.Sprintf("SELECT rowid, %s FROM %s WHERE %s IS NOT NULL",
		target.column, target.table, target.column)

	records, err := readMigrationRows(tx, selectQuery, target)
	if err != nil {
		return 0, err
	}

	//nolint:gosec // Identifiers are package constants, not caller input.
	updateQuery := fmt.Sprintf("UPDATE %s SET %s = ? WHERE rowid = ?", target.table, target.column)
	unparseable := 0
	for _, record := range records {
		normalized, ok := normalizedFeedMigrationTime(record.value)
		if !ok {
			unparseable++
			continue
		}
		if _, err := tx.Exec(updateQuery, normalized, record.rowID); err != nil {
			return 0, fmt.Errorf("failed to normalize %s.%s: %w", target.table, target.column, err)
		}
	}
	return unparseable, nil
}

// migrationRow is one rowid and its raw column value, buffered so the update
// loop below can run after the read cursor is closed.
type migrationRow struct {
	rowID int64
	value interface{}
}

// readMigrationRows buffers every non-NULL value in a column.
func readMigrationRows(tx *sql.Tx, query string, target migrationTimeColumn) ([]migrationRow, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s.%s: %w", target.table, target.column, err)
	}
	defer func() { _ = rows.Close() }()

	var records []migrationRow
	for rows.Next() {
		var record migrationRow
		if err := rows.Scan(&record.rowID, &record.value); err != nil {
			return nil, fmt.Errorf("failed to scan %s.%s: %w", target.table, target.column, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate %s.%s: %w", target.table, target.column, err)
	}
	return records, nil
}

// normalizedFeedMigrationTime converts one stored timestamp to its RFC3339Nano
// form, mapping a zero time to NULL. The second return value is false when the
// value matches no layout parseDatabaseTime understands.
func normalizedFeedMigrationTime(value interface{}) (interface{}, bool) {
	timestamp, err := parseDatabaseTime(value)
	if err != nil {
		return nil, false
	}
	if timestamp.IsZero() {
		return nil, true
	}
	return formatDatabaseTime(timestamp), true
}
