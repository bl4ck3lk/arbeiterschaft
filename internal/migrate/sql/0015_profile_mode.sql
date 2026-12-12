ALTER TABLE profiles
    ADD COLUMN mode text NOT NULL DEFAULT 'chat' CHECK (mode IN ('chat', 'decision'));
