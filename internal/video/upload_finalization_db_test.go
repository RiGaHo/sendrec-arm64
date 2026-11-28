package video

import (
	"context"
	"testing"
)

func TestUploadFinalizationSurvivesLostWorker_DB(t *testing.T) {
	ctx := context.Background()
	pool := accountDB(t)
	name := uniqueName(t)
	userID := mustID(t, pool, `INSERT INTO users (email, password, name)
		VALUES ($1, 'synthetic', 'Upload test') RETURNING id`, name+"@example.invalid")
	id := seedVideo(t, pool, userID, nil, name)
	mustExec(t, pool, `UPDATE videos SET status = 'uploading' WHERE id = $1`, id)

	queued, err := queueUploadFinalization(ctx, pool, id, userID, "processing", false)
	if err != nil || !queued {
		t.Fatalf("finalize: queued=%t, error=%v", queued, err)
	}
	queued, err = queueUploadFinalization(ctx, pool, id, userID, "processing", false)
	if err != nil || queued {
		t.Fatalf("repeat: queued=%t, error=%v", queued, err)
	}

	worker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = worker.Rollback(ctx) }()
	var lockedID string
	if err := worker.QueryRow(ctx, `SELECT video_id FROM upload_finalization
		WHERE video_id = $1 FOR UPDATE`, id).Scan(&lockedID); err != nil {
		t.Fatal(err)
	}
	if more, err := processUploadFinalization(ctx, pool, nil, videoReadyHook{}, ""); err != nil || more {
		t.Fatalf("work locked by another worker: processed=%t, error=%v", more, err)
	}

	// Simulate the old worker losing its connection after publishing but
	// before acknowledging the durable work row.
	mustExec(t, pool, `UPDATE videos SET status = 'ready', processing_started_at = NULL WHERE id = $1`, id)
	if err := worker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if more, err := processUploadFinalization(ctx, pool, nil, videoReadyHook{}, ""); err != nil || !more {
		t.Fatalf("resume published composite: processed=%t, error=%v", more, err)
	}
	if exists(t, pool, `SELECT 1 FROM upload_finalization WHERE video_id = $1`, id) {
		t.Fatal("completed work remains queued")
	}
	if more, err := processUploadFinalization(ctx, pool, nil, videoReadyHook{}, ""); err != nil || more {
		t.Fatalf("completed work was repeated: processed=%t, error=%v", more, err)
	}
}
