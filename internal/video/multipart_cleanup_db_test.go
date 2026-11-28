package video

import (
	"context"
	"errors"
	"testing"
)

type detachedUploadStore struct {
	*mockStorage
	failAbort bool
	aborted   []string
}

func (s *detachedUploadStore) MultipartUploadIDs(_ context.Context, key string) ([]string, error) {
	return []string{key + "-upload"}, nil
}

func (s *detachedUploadStore) AbortMultipartUpload(_ context.Context, key, id string) error {
	if s.failAbort {
		return errors.New("synthetic storage failure")
	}
	s.aborted = append(s.aborted, id)
	return nil
}

func TestDetachedUploadsRetireCompletedObjectsAfterCascade_DB(t *testing.T) {
	ctx := context.Background()
	pool := accountDB(t)
	name := uniqueName(t)
	userID := mustID(t, pool, `INSERT INTO users (email, password, name)
		VALUES ($1, 'synthetic', 'Cleanup test') RETURNING id`, name+"@example.invalid")
	id := seedVideo(t, pool, userID, nil, name)
	mainKey, webcamKey := name+"/file.mp4", name+"/webcam.webm"
	mustExec(t, pool, `INSERT INTO video_upload_objects
		(video_id, role, object_key, content_type, size_bytes, part_size_bytes, state)
		VALUES ($1, 'main', $2, 'video/mp4', 67108864, 67108864, 'complete'),
		       ($1, 'webcam', $3, 'video/webm', 42, NULL, 'pending')`, id, mainKey, webcamKey)

	// Account deletion removes the auto-created notification preferences before
	// deleting the user. Leave the video in place to exercise its FK cascade.
	mustExec(t, pool, `DELETE FROM notification_preferences WHERE user_id = $1`, userID)
	mustExec(t, pool, `DELETE FROM users WHERE id = $1`, userID)
	if exists(t, pool, `SELECT 1 FROM videos WHERE id = $1`, id) {
		t.Fatal("video should be cascade deleted")
	}

	objects := &detachedUploadStore{mockStorage: &mockStorage{}, failAbort: true}
	purgeDetachedUploadPlans(ctx, pool, objects)
	if !exists(t, pool, `SELECT 1 FROM video_upload_objects WHERE video_id = $1`, id) {
		t.Fatal("lost upload plans after storage failure")
	}
	objects.failAbort = false
	purgeDetachedUploadPlans(ctx, pool, objects)
	if exists(t, pool, `SELECT 1 FROM video_upload_objects WHERE video_id = $1`, id) {
		t.Fatal("detached upload plans remain after successful cleanup")
	}
	for _, key := range []string{mainKey, webcamKey} {
		if !exists(t, pool, `SELECT 1 FROM retired_objects WHERE key = $1 AND delete_after > now()`, key) {
			t.Errorf("missing durable deletion for %q", key)
		}
	}
	if len(objects.aborted) != 1 || objects.aborted[0] != mainKey+"-upload" {
		t.Fatalf("unexpected multipart aborts: %v", objects.aborted)
	}
}
