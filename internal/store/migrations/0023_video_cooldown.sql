CREATE TABLE video_cooldown (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    until  TEXT NOT NULL,
    reason TEXT NOT NULL,
    set_at TEXT NOT NULL
);
