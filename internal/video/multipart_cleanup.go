package video

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sendrec/sendrec/internal/database"
)

type multipartCleanupStorage interface {
	MultipartUploadIDs(context.Context, string) ([]string, error)
	AbortMultipartUpload(context.Context, string, string) error
}

func purgeUploadPlans(ctx context.Context, db database.DBTX, objects ObjectStorage, videoID string) error {
	store, ok := objects.(multipartCleanupStorage)
	if !ok {
		return nil
	}
	rows, err := db.Query(ctx, `SELECT object_key FROM video_upload_objects
		WHERE video_id = $1 AND part_size_bytes IS NOT NULL`, videoID)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, key := range keys {
		ids, err := store.MultipartUploadIDs(ctx, key)
		if err != nil {
			return fmt.Errorf("list retired multipart uploads: %w", err)
		}
		for _, id := range ids {
			if err := store.AbortMultipartUpload(ctx, key, id); err != nil {
				return fmt.Errorf("abort retired multipart upload: %w", err)
			}
		}
	}
	return nil
}

// Account deletion removes videos entirely. Keep their upload plans until
// open sessions have been aborted and all allocated keys are durably queued
// for deletion, including single PUTs and already completed multipart objects.
func purgeDetachedUploadPlans(ctx context.Context, db database.DBTX, objects ObjectStorage) {
	if _, ok := objects.(multipartCleanupStorage); !ok {
		return
	}
	rows, err := db.Query(ctx, `
		SELECT o.video_id FROM video_upload_objects o
		WHERE NOT EXISTS (SELECT 1 FROM videos v WHERE v.id = o.video_id)
		GROUP BY o.video_id ORDER BY min(o.updated_at) LIMIT 50`)
	if err != nil {
		slog.Error("cleanup: list detached upload plans", "error", err)
		return
	}
	var videos []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			slog.Error("cleanup: scan detached upload plan", "error", err)
			return
		}
		videos = append(videos, id)
	}
	if err := rows.Err(); err != nil {
		slog.Error("cleanup: read detached upload plans", "error", err)
		return
	}
	for _, id := range videos {
		if err := purgeUploadPlans(ctx, db, objects, id); err != nil {
			slog.Error("cleanup: detached upload not purged", "video_id", id, "error", err)
			if _, err := db.Exec(ctx, `UPDATE video_upload_objects SET updated_at = now() WHERE video_id = $1`, id); err != nil {
				slog.Error("cleanup: requeue detached upload", "video_id", id, "error", err)
			}
			continue
		}
		if _, err := db.Exec(ctx, `
			WITH detached AS (
			    DELETE FROM video_upload_objects o
			    WHERE o.video_id = $1
			      AND NOT EXISTS (SELECT 1 FROM videos v WHERE v.id = o.video_id)
			    RETURNING object_key
			)
			INSERT INTO retired_objects (key, delete_after)
			SELECT object_key, now() + INTERVAL '`+uploadURLGrace+`' FROM detached
			ON CONFLICT (key) DO UPDATE
			SET delete_after = GREATEST(retired_objects.delete_after, EXCLUDED.delete_after)`, id); err != nil {
			slog.Error("cleanup: retire detached upload objects", "video_id", id, "error", err)
		}
	}
}
