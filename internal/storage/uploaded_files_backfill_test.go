package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 0032 backfills referenced_at for every upload recorded before it.
// Without that, the retention job's first pass would delete media already
// attached to live posts: rows written between migration 0030 and 0032 belong
// to posts created when nothing marked their files.
//
// This runs the real migration file against a scratch schema, so it follows
// the migration rather than restating it, and does not depend on what other
// tests in this package have written.
func TestMigration0032BackfillsExistingUploadsAsReferenced(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	schema := fmt.Sprintf("backfilltest_%d", time.Now().UnixNano())
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()

	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &Postgres{Pool: pool}

	dir := t.TempDir()
	// A stand-in for the schema as migration 0030 left it: uploads recorded
	// with no way to tell whether a post uses them.
	before := `CREATE TABLE uploaded_files (
	    id TEXT PRIMARY KEY,
	    group_id TEXT NOT NULL,
	    uploader_id TEXT NOT NULL,
	    size_bytes BIGINT NOT NULL,
	    content_type TEXT NOT NULL,
	    storage_path TEXT NOT NULL,
	    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
	);
	INSERT INTO uploaded_files (id, group_id, uploader_id, size_bytes, content_type, storage_path)
	VALUES ('PF-INUSE', 'G-1', 'U-1', 1024, 'image/png', 'G-1/PF-INUSE.png');`
	if err := os.WriteFile(filepath.Join(dir, "0001_before.sql"), []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	real0032, err := os.ReadFile(filepath.Join(repoMigrationsDir(), "0032_uploaded_files_referenced.sql"))
	if err != nil {
		t.Fatalf("read migration 0032: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "0002_referenced.sql"), real0032, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := db.RunMigrations(ctx, dir); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	var referencedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT referenced_at FROM uploaded_files WHERE id = 'PF-INUSE'`).Scan(&referencedAt); err != nil {
		t.Fatalf("read backfilled row: %v", err)
	}
	if referencedAt == nil {
		t.Fatal("an upload recorded before the migration was left unreferenced; the retention job would delete a live post's media")
	}

	// A file uploaded after the migration starts out unreferenced, so the job
	// can still reclaim it once it has been abandoned.
	if _, err := pool.Exec(ctx, `
		INSERT INTO uploaded_files (id, group_id, uploader_id, size_bytes, content_type, storage_path)
		VALUES ('PF-NEW', 'G-1', 'U-1', 1024, 'image/png', 'G-1/PF-NEW.png')`); err != nil {
		t.Fatalf("insert post-migration upload: %v", err)
	}
	var newReferencedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT referenced_at FROM uploaded_files WHERE id = 'PF-NEW'`).Scan(&newReferencedAt); err != nil {
		t.Fatalf("read new row: %v", err)
	}
	if newReferencedAt != nil {
		t.Fatal("a new upload should start unreferenced, or nothing would ever be reclaimed")
	}
}

func repoMigrationsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "migrations")
}
