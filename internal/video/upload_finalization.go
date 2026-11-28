package video

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/webhook"
)

func queueUploadFinalization(ctx context.Context, db database.DBTX, videoID, userID, status string, noiseReduction bool) (bool, error) {
	tag, err := db.Exec(ctx, `
		WITH finalized AS (
		    UPDATE videos SET status = $1,
		        processing_started_at = CASE WHEN $1 = 'processing' THEN now() ELSE NULL END,
		        noise_reduction = $4,
		        thumbnail_version = media_version - 1,
		        transcript_status = CASE WHEN $1 = 'ready' AND $5 AND transcript_status = 'none'
		                                 THEN 'pending' ELSE transcript_status END,
		        updated_at = now()
		    WHERE id = $2 AND user_id = $3 AND status = 'uploading'
		    RETURNING id
		)
		INSERT INTO upload_finalization (video_id, composite)
		SELECT id, $1 = 'processing' FROM finalized`, status, videoID, userID, noiseReduction, isTranscriptionEnabled())
	return tag.RowsAffected() == 1, err
}

// StartUploadFinalizationWorker recovers committed work immediately at startup.
// The row lock belongs to the current database session and is released on
// process death, so replicas cannot concurrently process the same upload.
func StartUploadFinalizationWorker(ctx context.Context, pool *pgxpool.Pool, objects ObjectStorage, hooks *webhook.Client, baseURL, noiseFilter string, interval time.Duration) {
	ready := videoReadyHook{hooks, baseURL}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			more, err := processUploadFinalization(ctx, pool, objects, ready, noiseFilter)
			if err != nil && ctx.Err() == nil {
				slog.Error("upload finalization worker", "error", err)
			}
			if more && err == nil {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func processUploadFinalization(ctx context.Context, pool *pgxpool.Pool, objects ObjectStorage, ready videoReadyHook, noiseFilter string) (bool, error) {
	// Use a separate session for the work lock so the media operations can
	// still use a pool configured with a single application connection.
	lockConn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return false, err
	}
	defer func() { _ = lockConn.Close(context.WithoutCancel(ctx)) }()
	tx, err := lockConn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var id string
	var composite bool
	err = tx.QueryRow(ctx, `
		SELECT video_id, composite FROM upload_finalization
		ORDER BY queued_at, video_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &composite)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var status, fileKey, contentType, userID, shareToken string
	var webcamKey *string
	var duration int
	var noiseReduction, owesThumbnail bool
	err = pool.QueryRow(ctx, `
		SELECT status, file_key, content_type, user_id, share_token, webcam_key, duration, noise_reduction, thumbnail_version < media_version
		FROM videos WHERE id = $1`, id).
		Scan(&status, &fileKey, &contentType, &userID, &shareToken, &webcamKey, &duration, &noiseReduction, &owesThumbnail)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}

	if status == "processing" && composite && webcamKey != nil {
		jobCtx, cancel := context.WithTimeout(ctx, compositeTimeout(duration))
		CompositeWithWebcam(jobCtx, pool, objects, id, fileKey, *webcamKey, thumbnailFileKey(userID, shareToken), contentType)
		cancel()
		if err := pool.QueryRow(ctx, `SELECT status FROM videos WHERE id = $1`, id).Scan(&status); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if status == "processing" {
			// This attempt failed before publishing. Defer it behind other work.
			if _, err := tx.Exec(ctx, `UPDATE upload_finalization SET queued_at = now() WHERE video_id = $1`, id); err != nil {
				return false, err
			}
			return false, tx.Commit(ctx)
		}
	}

	if status == "ready" {
		if composite {
			// The composite may have published just before the old worker died.
			// Give any remaining follow-up to the existing persistent workers.
			if isTranscriptionEnabled() {
				if _, err := tx.Exec(ctx, `UPDATE videos SET transcript_status = 'pending'
					WHERE id = $1 AND status = 'ready' AND transcript_status = 'none'`, id); err != nil {
					return false, err
				}
			}
		} else {
			filter := ""
			if noiseReduction {
				filter = noiseFilter
			}
			if duration == 0 {
				jobCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				probeDuration(jobCtx, pool, objects, id, fileKey)
				cancel()
			}
			if owesThumbnail {
				jobCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				GenerateThumbnail(jobCtx, pool, objects, id, thumbnailFileKey(userID, shareToken))
				cancel()
			}
			jobCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			switch contentType {
			case "video/webm":
				TranscodeWebMAsync(jobCtx, pool, objects, id, fileKey, filter)
			case "video/mp4", "video/quicktime":
				NormalizeVideoAsync(jobCtx, pool, objects, id, fileKey, filter)
			}
			cancel()
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM upload_finalization WHERE video_id = $1`, id); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if composite && status == "ready" {
		ready.send(userID, id, shareToken, duration)
	}
	return true, nil
}
