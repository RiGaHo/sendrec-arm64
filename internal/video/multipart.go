package video

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/auth"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/storage"
)

// MultipartCompleteBodyLimit accommodates 10,000 quoted S3 ETags while
// bounding JSON allocation independently of ordinary video requests.
const MultipartCompleteBodyLimit int64 = 2 * 1024 * 1024

type multipartRequest struct {
	Number int32    `json:"number"`
	ETags  []string `json:"etags"`
}

func (h *Handler) SignMultipartPart(w http.ResponseWriter, r *http.Request) {
	h.handleMultipart(w, r, false)
}

func (h *Handler) CompleteMultipartObject(w http.ResponseWriter, r *http.Request) {
	h.handleMultipart(w, r, true)
}

func (h *Handler) handleMultipart(w http.ResponseWriter, r *http.Request, complete bool) {
	store, ok := h.storage.(*storage.Storage)
	pool, canBegin := h.db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok || !canBegin {
		httputil.WriteError(w, http.StatusServiceUnavailable, "multipart uploads are unavailable")
		return
	}
	var req multipartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "upload request body is too large")
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ctx := r.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "could not start upload operation")
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	videoID, role := chi.URLParam(r, "id"), chi.URLParam(r, "role")
	var key, contentType, state string
	var uploadID *string
	var size, partSize int64
	err = tx.QueryRow(ctx, `
		SELECT o.object_key, o.content_type, o.size_bytes, o.part_size_bytes, o.upload_id, o.state
		FROM videos v JOIN video_upload_objects o ON o.video_id = v.id
		WHERE v.id = $1 AND o.role = $2 AND v.user_id = $3
		  AND v.organization_id IS NOT DISTINCT FROM NULLIF($4, '')::uuid
		  AND v.status = 'uploading' AND o.part_size_bytes IS NOT NULL
		FOR UPDATE OF v, o`, videoID, role, auth.UserIDFromContext(ctx), auth.OrgIDFromContext(ctx)).
		Scan(&key, &contentType, &size, &partSize, &uploadID, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusNotFound, "upload not found")
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "could not load upload")
		return
	}
	if state == "aborted" {
		httputil.WriteError(w, http.StatusConflict, "upload aborted")
		return
	}

	if complete {
		if uploadID == nil {
			httputil.WriteError(w, http.StatusConflict, "upload has no parts")
			return
		}
		verify := func() bool {
			actualSize, actualType, err := store.HeadObject(ctx, key)
			return err == nil && actualSize == size && actualType == contentType
		}
		if !verify() {
			if state == "complete" {
				httputil.WriteError(w, http.StatusBadGateway, "stored object could not be verified")
				return
			}
			parts, err := store.ListParts(ctx, key, *uploadID)
			if err != nil {
				httputil.WriteError(w, http.StatusBadGateway, "could not list upload parts")
				return
			}
			completed, err := storage.ValidateMultipartParts(size, partSize, parts, req.ETags)
			if err != nil {
				httputil.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := store.CompleteMultipartUpload(ctx, key, *uploadID, completed); err != nil {
				slog.Warn("multipart completion returned an error", "video_id", videoID, "error", err)
			}
			if !verify() {
				httputil.WriteError(w, http.StatusBadGateway, "stored object could not be verified")
				return
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE video_upload_objects SET state = 'complete', updated_at = now() WHERE video_id = $1 AND role = $2`, videoID, role); err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "could not save upload completion")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "could not save upload completion")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if state == "complete" {
		httputil.WriteError(w, http.StatusConflict, "upload already completed")
		return
	}
	length, err := storage.MultipartPartSize(size, partSize, req.Number)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if uploadID == nil {
		ids, err := store.MultipartUploadIDs(ctx, key)
		if err != nil {
			httputil.WriteError(w, http.StatusBadGateway, "could not recover upload")
			return
		}
		for _, id := range ids {
			if err := store.AbortMultipartUpload(ctx, key, id); err != nil {
				httputil.WriteError(w, http.StatusBadGateway, "could not recover upload")
				return
			}
		}
		id, err := store.CreateMultipartUpload(ctx, key, contentType)
		if err != nil {
			httputil.WriteError(w, http.StatusBadGateway, "could not create multipart upload")
			return
		}
		uploadID = &id
		if _, err := tx.Exec(ctx, `UPDATE video_upload_objects SET upload_id = $3, state = 'uploading', updated_at = now() WHERE video_id = $1 AND role = $2`, videoID, role, id); err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "could not save upload")
			return
		}
	}
	url, err := store.PresignUploadPart(ctx, key, *uploadID, req.Number, length, videoUploadURLLifetime)
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "could not sign upload part")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "could not save upload")
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"uploadUrl": url})
}

// AbortVideoUpload retires the whole planned video, including mixed single-PUT
// and multipart objects. The existing cleanup worker retries failed deletes.
func (h *Handler) AbortVideoUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	videoID := chi.URLParam(r, "id")
	var fileKey string
	var webcamKey *string
	err := h.db.QueryRow(ctx, `
		UPDATE videos v SET status = 'deleted', updated_at = now()
		WHERE v.id = $1 AND v.user_id = $2
		  AND v.organization_id IS NOT DISTINCT FROM NULLIF($3, '')::uuid
		  AND v.status = 'uploading'
		  AND EXISTS (SELECT 1 FROM video_upload_objects o WHERE o.video_id = v.id)
		RETURNING v.file_key, v.webcam_key`,
		videoID, auth.UserIDFromContext(ctx), auth.OrgIDFromContext(ctx)).Scan(&fileKey, &webcamKey)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusInternalServerError, "could not abort upload")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		var status string
		err := h.db.QueryRow(ctx, `SELECT status FROM videos
			WHERE id = $1 AND user_id = $2
			  AND organization_id IS NOT DISTINCT FROM NULLIF($3, '')::uuid`,
			videoID, auth.UserIDFromContext(ctx), auth.OrgIDFromContext(ctx)).Scan(&status)
		if err != nil || status != "deleted" {
			httputil.WriteError(w, http.StatusNotFound, "upload not found")
			return
		}
	} else {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := purgeVideoObjects(ctx, h.db, h.storage, videoID, &fileKey, webcamKey); err != nil {
				slog.Error("upload abort: objects not purged, cleanup will retry", "video_id", videoID, "error", err)
			}
		}()
	}
	w.WriteHeader(http.StatusNoContent)
}
