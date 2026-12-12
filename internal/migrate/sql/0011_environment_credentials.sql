ALTER TABLE connections ADD COLUMN key_env text NOT NULL DEFAULT '';
ALTER TABLE connections ADD CONSTRAINT single_credential CHECK (key_env = '' OR key_ciphertext IS NULL);
