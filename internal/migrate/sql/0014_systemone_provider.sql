ALTER TABLE connections DROP CONSTRAINT connections_api_format_check;
ALTER TABLE connections ADD CONSTRAINT connections_api_format_check
    CHECK (api_format IN ('openai', 'anthropic', 'scripted', 'systemone'));

ALTER TABLE tasks
    ADD COLUMN questions jsonb;
