-- What a chat model that can see pictures wrote about each one. It goes when the photo does.
CREATE TABLE picture_descriptions (
    media_key    TEXT PRIMARY KEY REFERENCES media_items(media_key) ON DELETE CASCADE,
    text         TEXT NOT NULL,        -- empty while none could be had
    made_by      TEXT NOT NULL,        -- model and language it was last asked under
    failed       INTEGER NOT NULL,     -- the last asking brought nothing usable
    described_at TEXT NOT NULL
);
