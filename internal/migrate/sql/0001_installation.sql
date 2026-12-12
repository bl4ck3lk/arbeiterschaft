CREATE TABLE installation (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    app_id     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
