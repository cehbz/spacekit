package store

// schemaV0 is the schema as it stood at user_version 0, from which migrations
// 1 onward bring a database forward; tests build old databases from it.
const schemaV0 = `-- Version 0. Later shapes (stream, app, window.app_id, placement's space key) are in store.go's migrations.

-- One arrangement per display set (sorted display UUIDs, comma-joined).
CREATE TABLE IF NOT EXISTS arrangement (
  id          INTEGER PRIMARY KEY,
  display_set TEXT NOT NULL UNIQUE
);

-- The spaces an arrangement has had, by space key, with their position.
CREATE TABLE IF NOT EXISTS space (
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  key            TEXT    NOT NULL,
  display        TEXT    NOT NULL,
  idx            INTEGER NOT NULL,
  PRIMARY KEY (arrangement_id, key)
);

-- A lasting window identity.
CREATE TABLE IF NOT EXISTS window (
  id         INTEGER PRIMARY KEY,
  bundle     TEXT    NOT NULL,
  app        TEXT    NOT NULL,
  title      TEXT    NOT NULL,
  first_seen INTEGER NOT NULL
);

-- The window-server id a window has in one login session (its start, unix
-- seconds). Migration 7 renames the column boot to session.
CREATE TABLE IF NOT EXISTS binding (
  window_id INTEGER NOT NULL REFERENCES window(id),
  boot      INTEGER NOT NULL,
  wid       INTEGER NOT NULL,
  PRIMARY KEY (boot, wid)
);

-- One look or event that altered the record (at: unix milliseconds).
CREATE TABLE IF NOT EXISTS change (
  id    INTEGER PRIMARY KEY,
  at    INTEGER NOT NULL,
  cause TEXT    NOT NULL,
  note  TEXT    NOT NULL DEFAULT ''
);

-- What a change did to one window: adopted, bound, dirty, restored, clean, failed,
-- unkept, undone; older rows also repaired, released, gave up.
CREATE TABLE IF NOT EXISTS event (
  id        INTEGER PRIMARY KEY,
  change_id INTEGER NOT NULL REFERENCES change(id),
  window_id INTEGER NOT NULL REFERENCES window(id),
  kind      TEXT    NOT NULL
);

-- System-versioned placements: a row is current while closed_by is NULL.
CREATE TABLE IF NOT EXISTS placement (
  id             INTEGER PRIMARY KEY,
  window_id      INTEGER NOT NULL REFERENCES window(id),
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  space          TEXT    NOT NULL,
  x REAL NOT NULL, y REAL NOT NULL, w REAL NOT NULL, h REAL NOT NULL,
  opened_by      INTEGER NOT NULL REFERENCES change(id),
  closed_by      INTEGER REFERENCES change(id)
);
CREATE UNIQUE INDEX IF NOT EXISTS placement_current
  ON placement(window_id, arrangement_id) WHERE closed_by IS NULL;

-- The dirty windows, with how far the last restore got. Migration 11 renames the
-- table to dirty.
CREATE TABLE IF NOT EXISTS owed (
  window_id      INTEGER NOT NULL REFERENCES window(id),
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  progress       INTEGER NOT NULL DEFAULT 0,
  since          INTEGER NOT NULL REFERENCES change(id),
  PRIMARY KEY (window_id, arrangement_id)
);
`
