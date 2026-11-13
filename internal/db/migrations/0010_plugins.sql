-- Plugins found in plugins_dir; the admin switches them on (takes effect
-- after a restart). name/version are remembered from the last load.
CREATE TABLE plugins (
    file       TEXT PRIMARY KEY,
    enabled    INTEGER NOT NULL DEFAULT 0,
    name       TEXT,
    version    TEXT
);
