-- The current schema, version len(migrations) in store.go: a fresh store takes
-- it whole, and an older store is brought to it by the migrations.

-- One arrangement per display set (sorted display UUIDs, comma-joined).
CREATE TABLE arrangement (
  id          INTEGER PRIMARY KEY,
  display_set TEXT NOT NULL UNIQUE
);

-- The spaces an arrangement has had, by space key, with their position. A
-- display's fullscreen row holds the fullscreen targets on that display.
CREATE TABLE space (
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  key            TEXT    NOT NULL,
  display        TEXT    NOT NULL,
  idx            INTEGER NOT NULL,
  fullscreen     INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (arrangement_id, key)
);

-- An app, by bundle id or, when it has none, by name.
CREATE TABLE app (
  id     INTEGER PRIMARY KEY,
  bundle TEXT NOT NULL,
  name   TEXT NOT NULL
);
CREATE UNIQUE INDEX app_key ON app(CASE WHEN bundle <> '' THEN 'b:' || bundle ELSE 'o:' || name END);

-- The logins (a login session's start, unix seconds) at whose first
-- reconciliation each app had a window.
CREATE TABLE app_login (
  app_id  INTEGER NOT NULL REFERENCES app(id),
  session INTEGER NOT NULL,
  PRIMARY KEY (app_id, session)
);

-- One look or event that altered the record (at: unix milliseconds).
CREATE TABLE change (
  id    INTEGER PRIMARY KEY,
  at    INTEGER NOT NULL,
  cause TEXT    NOT NULL,
  note  TEXT    NOT NULL DEFAULT ''
);

-- A lasting window identity; unkept_by is the change that marked the record
-- not standard, NULL while unmarked.
CREATE TABLE window (
  id         INTEGER PRIMARY KEY,
  app_id     INTEGER NOT NULL REFERENCES app(id),
  title      TEXT    NOT NULL,
  first_seen INTEGER NOT NULL,
  unkept_by  INTEGER REFERENCES change(id)
);
CREATE INDEX window_app ON window(app_id);

-- The window-server id a window has in one login session (its start, unix
-- seconds).
CREATE TABLE binding (
  window_id INTEGER NOT NULL REFERENCES window(id),
  session   INTEGER NOT NULL,
  wid       INTEGER NOT NULL,
  PRIMARY KEY (session, wid)
);

-- What a change did to one window: adopted, bound, dirty, restored, clean, failed,
-- unkept, undone; older rows also repaired, released, gave up.
CREATE TABLE event (
  id        INTEGER PRIMARY KEY,
  change_id INTEGER NOT NULL REFERENCES change(id),
  window_id INTEGER NOT NULL REFERENCES window(id),
  kind      TEXT    NOT NULL
);

-- System-versioned placements: a row is current while closed_by is NULL.
CREATE TABLE placement (
  id             INTEGER PRIMARY KEY,
  window_id      INTEGER NOT NULL REFERENCES window(id),
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  space          TEXT    NOT NULL,
  x REAL NOT NULL, y REAL NOT NULL, w REAL NOT NULL, h REAL NOT NULL,
  opened_by      INTEGER NOT NULL REFERENCES change(id),
  closed_by      INTEGER REFERENCES change(id),
  FOREIGN KEY (arrangement_id, space) REFERENCES space(arrangement_id, key)
);
CREATE UNIQUE INDEX placement_current
  ON placement(window_id, arrangement_id) WHERE closed_by IS NULL;

-- The dirty windows, with how far the last restore got.
CREATE TABLE dirty (
  window_id      INTEGER NOT NULL REFERENCES window(id),
  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
  progress       INTEGER NOT NULL DEFAULT 0,
  since          INTEGER NOT NULL REFERENCES change(id),
  left_space      TEXT,    -- where a failed restore left the window; NULL until one fails
  left_fullscreen TEXT,
  left_x REAL, left_y REAL, left_w REAL, left_h REAL,
  PRIMARY KEY (window_id, arrangement_id)
);

-- The raw window-server events, for the log.
CREATE TABLE stream (
  id      INTEGER PRIMARY KEY,
  at      INTEGER NOT NULL,
  kind    TEXT    NOT NULL,
  payload TEXT    NOT NULL
);
CREATE INDEX stream_at ON stream(at);

-- System-versioned hidden targets, one per app across every arrangement: a
-- row is current while closed_by is NULL.
CREATE TABLE app_target (
  id        INTEGER PRIMARY KEY,
  app_id    INTEGER NOT NULL REFERENCES app(id),
  hidden    INTEGER NOT NULL,
  opened_by INTEGER NOT NULL REFERENCES change(id),
  closed_by INTEGER REFERENCES change(id)
);
CREATE UNIQUE INDEX app_target_current ON app_target(app_id) WHERE closed_by IS NULL;

-- The dirty apps, with how far the last restore got.
CREATE TABLE app_dirty (
  app_id   INTEGER PRIMARY KEY REFERENCES app(id),
  progress INTEGER NOT NULL DEFAULT 0,
  since    INTEGER NOT NULL REFERENCES change(id)
);

-- What a change did to one app's hidden state: adopted, dirty, restored,
-- clean, failed, undone.
CREATE TABLE app_event (
  id        INTEGER PRIMARY KEY,
  change_id INTEGER NOT NULL REFERENCES change(id),
  app_id    INTEGER NOT NULL REFERENCES app(id),
  kind      TEXT    NOT NULL
);

-- An app's last quit that ended windows (DESIGN.md, App): its login session
-- (start, unix seconds), its termination (unix ms), and its relaunch, the
-- app's first launch after it in the session (unix ms; NULL until then).
CREATE TABLE app_quit (
  app_id     INTEGER PRIMARY KEY REFERENCES app(id),
  session    INTEGER NOT NULL,
  at         INTEGER NOT NULL,
  relaunched INTEGER
);

-- The windows an app quit with.
CREATE TABLE quit_window (
  app_id    INTEGER NOT NULL REFERENCES app_quit(app_id),
  window_id INTEGER NOT NULL REFERENCES window(id),
  PRIMARY KEY (app_id, window_id)
);
