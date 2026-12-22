CREATE TABLE IF NOT EXISTS api (
    backend TEXT NOT NULL PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS endpoint (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend TEXT,
    path TEXT NOT NULL,
    method TEXT NOT NULL,
    operation BLOB NOT NULL,
    UNIQUE(backend, path, method),
    FOREIGN KEY (backend) REFERENCES api(backend) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_path_method ON endpoint(backend, method);