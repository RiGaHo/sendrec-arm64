-- Cleanup needs these keys even after account deletion removes a video.
CREATE TABLE video_upload_objects (
    video_id UUID NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('main', 'webcam')),
    object_key TEXT NOT NULL UNIQUE,
    content_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL CHECK (size_bytes > 0),
    part_size_bytes BIGINT CHECK (part_size_bytes BETWEEN 5242880 AND 5368709120),
    upload_id TEXT,
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'uploading', 'completing', 'complete', 'aborted')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (video_id, role)
);
