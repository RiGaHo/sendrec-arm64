-- No FK: a worker locks the work row while media code updates the video
-- through the pool. Video deletion must not wait on that lock.
CREATE TABLE upload_finalization (
    video_id UUID PRIMARY KEY,
    composite BOOLEAN NOT NULL,
    queued_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
