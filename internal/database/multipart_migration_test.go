package database

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/sendrec/sendrec/migrations"
)

func TestMultipartMigrationPreservesExistingVideo(t *testing.T) {
	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	testURL, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	name := "multipart_migration_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.Pool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Pool.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop temporary migration database: %v", err)
		}
	}()

	testURL.Path = "/" + name
	db, err := Connect(ctx, testURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	migration, err := migrate.NewWithSourceInstance("iofs", source, migrationURL(testURL.String()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = migration.Close() }()

	if err := migration.Migrate(71); err != nil {
		t.Fatalf("initialize schema 71: %v", err)
	}

	var videoID string
	err = db.Pool.QueryRow(ctx, `
		WITH owner AS (
		    INSERT INTO users (email, password, name)
		    VALUES ('multipart-migration@example.invalid', 'synthetic', 'Migration test')
		    RETURNING id
		)
		INSERT INTO videos (user_id, title, file_key, share_token, status, file_size)
		SELECT id, 'Existing video', 'existing.webm', 'migration-test', 'ready', 123 FROM owner
		RETURNING id`).Scan(&videoID)
	if err != nil {
		t.Fatal(err)
	}

	if err := migration.Steps(1); err != nil {
		t.Fatalf("upgrade to schema 72: %v", err)
	}
	var plans int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM video_upload_objects").Scan(&plans); err != nil || plans != 0 {
		t.Fatalf("new upload table has %d plans, error %v", plans, err)
	}
	assertVideo := func() {
		t.Helper()
		var status, key string
		var size int64
		err := db.Pool.QueryRow(ctx, "SELECT status, file_key, file_size FROM videos WHERE id = $1", videoID).
			Scan(&status, &key, &size)
		if err != nil || status != "ready" || key != "existing.webm" || size != 123 {
			t.Fatalf("existing video changed: status %q, key %q, size %d, error %v", status, key, size, err)
		}
	}
	assertVideo()

	if err := migration.Steps(-1); err != nil {
		t.Fatalf("downgrade to schema 71: %v", err)
	}
	assertVideo()
	var tableExists bool
	if err := db.Pool.QueryRow(ctx, "SELECT to_regclass('video_upload_objects') IS NOT NULL").Scan(&tableExists); err != nil || tableExists {
		t.Fatalf("upload table after downgrade: exists=%t, error %v", tableExists, err)
	}
}
