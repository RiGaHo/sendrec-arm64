package video

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aws/smithy-go"
	"github.com/sendrec/sendrec/internal/auth"
	"github.com/sendrec/sendrec/internal/storage"
)

const videoUploadURLLifetime = 30 * time.Minute

var errInvalidUploadPlan = errors.New("uploaded objects do not match the upload plan")

func uploadHeadErrorStatus(err error) int {
	var response smithy.APIError
	if errors.As(err, &response) {
		switch response.ErrorCode() {
		case "404", "NotFound", "NoSuchKey":
			return http.StatusBadRequest
		}
	}
	return http.StatusBadGateway
}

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
		SELECT o.object_key, o.content_type, o.size_bytes, o.part_size_bytes, o.state,
		       v.organization_id IS NOT DISTINCT FROM NULLIF($2, '')::uuid
		FROM video_upload_objects o JOIN videos v ON v.id = o.video_id
		WHERE o.video_id = $1`, videoID, auth.OrgIDFromContext(ctx))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var object uploadObject
		var state string
		var inOrganization bool
		if err := rows.Scan(&object.key, &object.contentType, &object.size, &object.partSize, &state, &inOrganization); err != nil {
			return err
		}
		if !inOrganization {
			return errInvalidUploadPlan
		}
		if state == "aborted" || (object.partSize != nil && state != "complete") {
			return errInvalidUploadPlan
		}
		size, contentType, err := h.storage.HeadObject(ctx, object.key)
		if err != nil {
			if uploadHeadErrorStatus(err) == http.StatusBadRequest {
				return errInvalidUploadPlan
			}
			return fmt.Errorf("verify planned object in storage: %w", err)
		}
		if size != object.size || contentType != object.contentType {
			return errInvalidUploadPlan
		}
	}
	return rows.Err()
}

// plannedUploadFinalized recognizes a retry after the conditional status update
// already won. Legacy updates retain their existing response contract.
func (h *Handler) plannedUploadFinalized(ctx context.Context, videoID, userID string) bool {
	if _, ok := h.storage.(interface{ UploadPartSize() int64 }); !ok {
		return false
	}
	var finalized bool
	err := h.db.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1 FROM videos v
		    WHERE v.id = $1 AND v.user_id = $2
		      AND v.organization_id IS NOT DISTINCT FROM NULLIF($3, '')::uuid
		      AND v.status IN ('ready', 'processing')
		      AND EXISTS (SELECT 1 FROM video_upload_objects o WHERE o.video_id = v.id)
		)`, videoID, userID, auth.OrgIDFromContext(ctx)).Scan(&finalized)
	return err == nil && finalized
}
