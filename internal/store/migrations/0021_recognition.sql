-- Photo search and faces: what two services said about the pictures. All of it is derived from the
-- files and can be made again, except the names, and all of it goes when the photo does.
CREATE TABLE picture_vectors (
    media_key TEXT PRIMARY KEY REFERENCES media_items(media_key) ON DELETE CASCADE,
    vector    BLOB NOT NULL
);

-- A row for every picture a service has been asked about, so that a photo with no face in it is
-- not asked about again. model is the identity the answer was made under.
CREATE TABLE picture_scans (
    media_key  TEXT NOT NULL REFERENCES media_items(media_key) ON DELETE CASCADE,
    service    TEXT NOT NULL CHECK (service IN ('search', 'faces')),
    model      TEXT NOT NULL,
    readable   INTEGER NOT NULL,
    scanned_at TEXT NOT NULL,
    PRIMARY KEY (media_key, service)
);

CREATE TABLE people (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    name          TEXT NOT NULL DEFAULT '',
    hidden        INTEGER NOT NULL DEFAULT 0,
    cover         BLOB,
    cover_face_id INTEGER
);

-- AUTOINCREMENT because a face's id outlives the face: it is the version in a cover's address, and
-- a cover being cut while its photo is moved away is refused by the id no longer naming that face.
CREATE TABLE faces (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    media_key     TEXT NOT NULL REFERENCES media_items(media_key) ON DELETE CASCADE,
    person_id     INTEGER REFERENCES people(id) ON DELETE SET NULL,
    x0            REAL NOT NULL,
    y0            REAL NOT NULL,
    x1            REAL NOT NULL,
    y1            REAL NOT NULL,
    score         REAL NOT NULL,
    vector        BLOB NOT NULL
);
CREATE INDEX faces_media_key ON faces(media_key);
CREATE INDEX faces_person ON faces(person_id, media_key);
-- The order covers are picked in (bestFaceFirst in faces.go), so that listing people whose cover
-- has not been cut yet reads one face of each and not all of them.
CREATE INDEX faces_best ON faces(person_id, (score >= 0.8) DESC, (x1 - x0) * (y1 - y0) DESC, id);

-- The people a face was taken out of, one row for each, so that it is never put back with any of
-- them.
CREATE TABLE face_exclusions (
    face_id   INTEGER NOT NULL REFERENCES faces(id) ON DELETE CASCADE,
    person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    PRIMARY KEY (face_id, person_id)
);
CREATE INDEX face_exclusions_person ON face_exclusions(person_id);

CREATE TABLE people_kept_apart (
    a INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    b INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    PRIMARY KEY (a, b),
    CHECK (a < b)
);

-- One row. face_scanning_stopped is here rather than in config.toml so that deleting all face data
-- holds across a restart without rewriting the file. erasures counts the times something was erased
-- that state.backup.db may still hold, and erasures_copied is how many of those the copy is known to
-- be without.
CREATE TABLE recognition_state (
    only                  INTEGER PRIMARY KEY CHECK (only = 1),
    face_scanning_stopped INTEGER NOT NULL DEFAULT 0,
    erasures              INTEGER NOT NULL DEFAULT 0,
    erasures_copied       INTEGER NOT NULL DEFAULT 0
);
INSERT INTO recognition_state (only) VALUES (1);
