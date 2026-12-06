-- Chat runs (plan stage 4): the API reports tokens only, so cost_usd stays NULL.
ALTER TABLE messages ADD COLUMN error TEXT;
ALTER TABLE messages ADD COLUMN prompt_tokens INTEGER;
ALTER TABLE messages ADD COLUMN completion_tokens INTEGER;
ALTER TABLE messages ADD COLUMN total_tokens INTEGER;
CREATE UNIQUE INDEX threads_ref ON threads(ref) WHERE deleted_at IS NULL;
