package video

import (
	"context"
	"fmt"
	"time"

	"github.com/sendrec/sendrec/internal/storage"
)

const videoUploadURLLifetime = 30 * time.Minute

type uploadObject struct {
	key         string
	contentType string
	size        int64
	partSize    *int64
}

func (h *Handler) planUploadObject(key, contentType string, size int64) (uploadObject, error) {
	object := uploadObject{key: key, contentType: contentType, size: size}
	if size <= 0 || (h.maxUploadBytes > 0 && size > h.maxUploadBytes) {
		return object, fmt.Errorf("invalid upload size")
	}
	store, ok := h.storage.(interface{ UploadPartSize() int64 })
	if !ok {
		return object, fmt.Errorf("multipart uploads are unavailable")
	}
	partSize := store.UploadPartSize()
	if size >= partSize {
		if _, err := storage.MultipartPartCount(size, partSize); err != nil {
			return object, err
		}
		object.partSize = &partSize
	}
	return object, nil
}

func (h *Handler) createPlannedVideo(ctx context.Context, userID string, orgID *string, title string, duration int, shareToken string, main uploadObject, webcam *uploadObject) (createResponse, error) {
	response := createResponse{ShareToken: shareToken, PartSize: main.partSize}
	var err error
	if main.partSize == nil {
		response.UploadURL, err = h.storage.GenerateUploadURL(ctx, main.key, main.contentType, main.size, videoUploadURLLifetime)
		if err != nil {
			return response, err
		}
	}

	var webcamKey, webcamType *string
	var webcamSize *int64
	if webcam != nil {
		webcamKey, webcamType, webcamSize = &webcam.key, &webcam.contentType, &webcam.size
		response.WebcamPartSize = webcam.partSize
		if webcam.partSize == nil {
			response.WebcamUploadURL, err = h.storage.GenerateUploadURL(ctx, webcam.key, webcam.contentType, webcam.size, videoUploadURLLifetime)
			if err != nil {
				return response, err
			}
		}
	}

	err = h.db.QueryRow(ctx, `
		WITH created AS (
		    INSERT INTO videos (user_id, organization_id, title, duration, file_size, file_key, share_token, webcam_key, content_type)
		    VALUES ($1, $2, $3, $4, $5, $6, $7, $9, $8) RETURNING id
		), planned AS (
		    INSERT INTO video_upload_objects (video_id, role, object_key, content_type, size_bytes, part_size_bytes)
		    SELECT created.id, objects.role, objects.key, objects.content_type, objects.size_bytes, objects.part_size
		    FROM created CROSS JOIN (VALUES
		        ('main', $6::text, $8::text, $5::bigint, $12::bigint),
		        ('webcam', $9::text, $10::text, $11::bigint, $13::bigint)
		    ) AS objects(role, key, content_type, size_bytes, part_size)
		    WHERE objects.key IS NOT NULL
		)
		SELECT id FROM created`, userID, orgID, title, duration, main.size, main.key,
		shareToken, main.contentType, webcamKey, webcamType, webcamSize,
		main.partSize, response.WebcamPartSize).Scan(&response.ID)
	return response, err
}

// verifyUploadPlan checks every planned object before the existing ready
// transition. Existing clients have no plan and retain their upload contract.
func (h *Handler) verifyUploadPlan(ctx context.Context, videoID string) error {
	if _, ok := h.storage.(interface{ UploadPartSize() int64 }); !ok {
		return nil
	}
	rows, err := h.db.Query(ctx, `
		SELECT object_key, content_type, size_bytes, part_size_bytes, state
		FROM video_upload_objects WHERE video_id = $1`, videoID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var object uploadObject
		var state string
		if err := rows.Scan(&object.key, &object.contentType, &object.size, &object.partSize, &state); err != nil {
			return err
		}
		if state == "aborted" || (object.partSize != nil && state != "complete") {
			return fmt.Errorf("planned upload is incomplete")
		}
		size, contentType, err := h.storage.HeadObject(ctx, object.key)
		if err != nil {
			return err
		}
		if size != object.size || contentType != object.contentType {
			return fmt.Errorf("uploaded object does not match the plan")
		}
	}
	return rows.Err()
}
