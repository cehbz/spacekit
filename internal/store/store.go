// Package store keeps the arrangement model in SQLite: windows and their
// bindings, one arrangement per display set, system-versioned placements and
// apps' hidden targets, dirty windows and apps, the journal of changes and
// events, and the event stream.
package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"log"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/layout"
)

//go:embed schema.sql
var schema string

type Store struct{ db *sql.DB }

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		db.Close()
		return nil, err
	}
	if v == 0 {
		// A fresh store takes the current schema whole.
		if err := createSchema(db); err != nil {
			db.Close()
			return nil, err
		}
	} else if err := migrate(db, v); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

// createSchema gives a fresh store the current schema and its version in one
// transaction, so a crash leaves no store with tables at version 0. A second
// process creating the same store at once fails on the existing tables, noisily.
func createSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

// migrations bring a database from PRAGMA user_version n to n+1. schema.sql
// is the schema at version len(migrations), for a fresh store; a store with
// user_version of 1 or more runs only the migrations it lacks.
var migrations = []string{
	`ALTER TABLE binding ADD COLUMN run INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE binding DROP COLUMN run`,
	`CREATE TABLE IF NOT EXISTS stream (
	  id      INTEGER PRIMARY KEY,
	  at      INTEGER NOT NULL,
	  kind    TEXT    NOT NULL,
	  payload TEXT    NOT NULL
	); CREATE INDEX IF NOT EXISTS stream_at ON stream(at)`,
	`DROP TABLE IF EXISTS disturbance`,
	// 5: app owns window; placement's space is declared against space.
	// Rebuilding tables that other tables reference needs foreign keys off
	// (SQLite's ALTER TABLE procedure); the connection pool holds one
	// connection, so the pragma applies to the statements that follow it.
	`PRAGMA foreign_keys = OFF;
	BEGIN;
	CREATE TABLE app (
	  id     INTEGER PRIMARY KEY,
	  bundle TEXT NOT NULL,
	  name   TEXT NOT NULL
	);
	CREATE UNIQUE INDEX app_key ON app(CASE WHEN bundle <> '' THEN 'b:' || bundle ELSE 'o:' || name END);
	INSERT INTO app(bundle, name)
	  SELECT bundle, app FROM (SELECT bundle, app, MAX(id) FROM window
	    GROUP BY CASE WHEN bundle <> '' THEN 'b:' || bundle ELSE 'o:' || app END);
	CREATE TABLE window_new (
	  id         INTEGER PRIMARY KEY,
	  app_id     INTEGER NOT NULL REFERENCES app(id),
	  title      TEXT    NOT NULL,
	  first_seen INTEGER NOT NULL
	);
	INSERT INTO window_new(id, app_id, title, first_seen)
	  SELECT w.id, a.id, w.title, w.first_seen
	  FROM window w JOIN app a
	    ON (CASE WHEN w.bundle <> '' THEN 'b:' || w.bundle ELSE 'o:' || w.app END)
	     = (CASE WHEN a.bundle <> '' THEN 'b:' || a.bundle ELSE 'o:' || a.name END);
	DROP TABLE window;
	ALTER TABLE window_new RENAME TO window;
	CREATE INDEX window_app ON window(app_id);
	CREATE TABLE placement_new (
	  id             INTEGER PRIMARY KEY,
	  window_id      INTEGER NOT NULL REFERENCES window(id),
	  arrangement_id INTEGER NOT NULL REFERENCES arrangement(id),
	  space          TEXT    NOT NULL,
	  x REAL NOT NULL, y REAL NOT NULL, w REAL NOT NULL, h REAL NOT NULL,
	  opened_by      INTEGER NOT NULL REFERENCES change(id),
	  closed_by      INTEGER REFERENCES change(id),
	  FOREIGN KEY (arrangement_id, space) REFERENCES space(arrangement_id, key)
	);
	INSERT INTO placement_new SELECT id, window_id, arrangement_id, space, x, y, w, h, opened_by, closed_by FROM placement;
	DROP TABLE placement;
	ALTER TABLE placement_new RENAME TO placement;
	CREATE UNIQUE INDEX placement_current ON placement(window_id, arrangement_id) WHERE closed_by IS NULL;
	PRAGMA user_version = 5;
	COMMIT;
	PRAGMA foreign_keys = ON;`,
	// 6: a display's fullscreen row in space holds the fullscreen targets on
	// that display; readers take the form from this column, not from the key.
	`ALTER TABLE space ADD COLUMN fullscreen INTEGER NOT NULL DEFAULT 0`,
	// 7: a binding lasts a login session, not a boot: the window server reuses
	// ids across the logins of one boot. The key is the session's start.
	`ALTER TABLE binding RENAME COLUMN boot TO session`,
	// 8: the logins at whose first reconciliation each app had a window.
	`CREATE TABLE app_login (
	  app_id  INTEGER NOT NULL REFERENCES app(id),
	  session INTEGER NOT NULL,
	  PRIMARY KEY (app_id, session)
	)`,
	// 9: seed app_login from the binding history. A change's login session
	// is the latest binding session at or before it; the login's first
	// reconciliation is its earliest adopt or bind, and an app is present at the
	// login when a window of it is adopted or bound within PresentWithin
	// (300000 ms) of that.
	`INSERT OR IGNORE INTO app_login(app_id, session)
	WITH ev AS (
	  SELECT w.app_id, c.at,
	         (SELECT MAX(session) FROM binding WHERE session <= c.at / 1000) AS session
	  FROM event e JOIN change c ON c.id = e.change_id JOIN window w ON w.id = e.window_id
	  WHERE e.kind IN ('adopted', 'bound')),
	first AS (SELECT session, MIN(at) AS at FROM ev WHERE session IS NOT NULL GROUP BY session)
	SELECT DISTINCT ev.app_id, ev.session FROM ev JOIN first f ON f.session = ev.session
	WHERE ev.at - f.at <= 300000`,
	// 10: a window record marked not standard (DESIGN.md, Window) holds the
	// change that marked it; NULL while unmarked.
	`ALTER TABLE window ADD COLUMN unkept_by INTEGER REFERENCES change(id)`,
	// 11: the table of dirty windows takes the domain's name, and its old
	// event kind and change cause follow.
	`ALTER TABLE owed RENAME TO dirty;
	UPDATE event SET kind = 'dirty' WHERE kind = 'owed';
	UPDATE change SET cause = 'dirty' WHERE cause = 'manual owe'`,
	// 12: the act of carrying a dirty window to its target is a restore, not a
	// put: its event kind, its change cause and its stream events follow.
	`UPDATE event SET kind = 'restored' WHERE kind = 'put';
	UPDATE change SET cause = 'restore ended' WHERE cause = 'put ended';
	UPDATE stream SET kind = 'restore ' || substr(kind, 5)
	  WHERE kind IN ('put wanted', 'put started', 'put ended');
	UPDATE stream SET payload = replace(payload, '"Cause":"put ended"', '"Cause":"restore ended"')
	  WHERE payload LIKE '%"Cause":"put ended"%'`,
	// 13: an app's hidden target, one across every arrangement and versioned
	// like a placement; dirty apps; and a change's events about apps
	// (DESIGN.md, Target, Dirty, Change).
	`CREATE TABLE app_target (
	  id        INTEGER PRIMARY KEY,
	  app_id    INTEGER NOT NULL REFERENCES app(id),
	  hidden    INTEGER NOT NULL,
	  opened_by INTEGER NOT NULL REFERENCES change(id),
	  closed_by INTEGER REFERENCES change(id)
	);
	CREATE UNIQUE INDEX app_target_current ON app_target(app_id) WHERE closed_by IS NULL;
	CREATE TABLE app_dirty (
	  app_id   INTEGER PRIMARY KEY REFERENCES app(id),
	  progress INTEGER NOT NULL DEFAULT 0,
	  since    INTEGER NOT NULL REFERENCES change(id)
	);
	CREATE TABLE app_event (
	  id        INTEGER PRIMARY KEY,
	  change_id INTEGER NOT NULL REFERENCES change(id),
	  app_id    INTEGER NOT NULL REFERENCES app(id),
	  kind      TEXT    NOT NULL
	)`,
	// 14: the windows an app quit with and its relaunch (DESIGN.md, App).
	`CREATE TABLE app_quit (
	  app_id     INTEGER PRIMARY KEY REFERENCES app(id),
	  session    INTEGER NOT NULL,
	  at         INTEGER NOT NULL,
	  relaunched INTEGER
	);
	CREATE TABLE quit_window (
	  app_id    INTEGER NOT NULL REFERENCES app_quit(app_id),
	  window_id INTEGER NOT NULL REFERENCES window(id),
	  PRIMARY KEY (app_id, window_id)
	)`,
	// 15: where a failed restore left the window (DESIGN.md, Dirty); NULL until
	// a restore of it fails, and for one that failed before this version.
	`ALTER TABLE dirty ADD COLUMN left_space TEXT;
	ALTER TABLE dirty ADD COLUMN left_fullscreen TEXT;
	ALTER TABLE dirty ADD COLUMN left_x REAL;
	ALTER TABLE dirty ADD COLUMN left_y REAL;
	ALTER TABLE dirty ADD COLUMN left_w REAL;
	ALTER TABLE dirty ADD COLUMN left_h REAL`,
}

func migrate(db *sql.DB, v int) error {
	from := v
	for ; v < len(migrations); v++ {
		if _, err := db.Exec(migrations[v]); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			return err
		}
	}
	if from < 5 && v >= 5 {
		var apps, wins int
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM app), (SELECT COUNT(*) FROM window)`).Scan(&apps, &wins); err != nil {
			return err
		}
		log.Printf("migrated to version %d: %d app(s), %d window(s) carried over", v, apps, wins)
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// Arrangement returns the arrangement for a display set, creating it on first use.
func (s *Store) Arrangement(displaySet string) (int64, error) {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO arrangement(display_set) VALUES (?)`, displaySet); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.QueryRow(`SELECT id FROM arrangement WHERE display_set = ?`, displaySet).Scan(&id)
	return id, err
}

// SetSpaces records the arrangement's spaces as seen now. A space no longer
// present keeps its row, so a placement on it still resolves by position.
func (s *Store) SetSpaces(arr int64, spaces []layout.SavedSpace) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sp := range spaces {
		if _, err := tx.Exec(`INSERT INTO space(arrangement_id, key, display, idx) VALUES (?, ?, ?, ?)
			ON CONFLICT(arrangement_id, key) DO UPDATE SET display = excluded.display, idx = excluded.idx`,
			arr, sp.UUID, sp.DisplayUUID, sp.Index); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Spaces returns every space the arrangement has had. The displays'
// fullscreen rows are not spaces and are left out.
func (s *Store) Spaces(arr int64) ([]layout.SavedSpace, error) {
	rows, err := s.db.Query(`SELECT key, display, idx FROM space WHERE arrangement_id = ? AND fullscreen = 0 ORDER BY display, idx`, arr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []layout.SavedSpace
	for rows.Next() {
		var sp layout.SavedSpace
		if err := rows.Scan(&sp.UUID, &sp.DisplayUUID, &sp.Index); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// Recorded returns the windows bound in this login session with their
// current placement in the arrangement, if any, whether they are dirty, and
// whether the record is marked not standard.
func (s *Store) Recorded(arr int64, session time.Time) ([]arrangement.Recorded, error) {
	rows, err := s.db.Query(`
		SELECT w.id, b.wid, p.space, COALESCE(sp.fullscreen, 0), COALESCE(sp.display, ''), p.x, p.y, p.w, p.h, d.progress,
		       d.left_space, d.left_fullscreen, d.left_x, d.left_y, d.left_w, d.left_h, w.unkept_by IS NOT NULL
		FROM binding b
		JOIN window w ON w.id = b.window_id
		LEFT JOIN placement p ON p.window_id = w.id AND p.arrangement_id = ?1 AND p.closed_by IS NULL
		LEFT JOIN space sp ON sp.arrangement_id = p.arrangement_id AND sp.key = p.space
		LEFT JOIN dirty d ON d.window_id = w.id AND d.arrangement_id = ?1
		WHERE b.session = ?2
		ORDER BY w.id`, arr, session.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []arrangement.Recorded
	for rows.Next() {
		var r arrangement.Recorded
		var space sql.NullString
		var fullscreen bool
		var display string
		var x, y, w, h sql.NullFloat64
		var progress sql.NullInt64
		var leftSpace, leftFullscreen sql.NullString
		var lx, ly, lw, lh sql.NullFloat64
		if err := rows.Scan(&r.Window, &r.Binding, &space, &fullscreen, &display, &x, &y, &w, &h, &progress,
			&leftSpace, &leftFullscreen, &lx, &ly, &lw, &lh, &r.Unkept); err != nil {
			return nil, err
		}
		if space.Valid {
			r.Placed = true
			r.Placement = readPlacement(space.String, fullscreen, display,
				layout.Rect{X: x.Float64, Y: y.Float64, W: w.Float64, H: h.Float64})
		}
		if progress.Valid {
			r.Dirty, r.Progress = true, arrangement.Progress(progress.Int64)
		}
		if leftSpace.Valid {
			r.Left = &arrangement.Placement{Space: leftSpace.String, Fullscreen: leftFullscreen.String,
				Frame: layout.Rect{X: lx.Float64, Y: ly.Float64, W: lw.Float64, H: lh.Float64}}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Record records a Change, in one transaction and under one change row: its
// decisions about windows, and about apps' hidden targets. A change that
// alters nothing writes nothing.
func (s *Store) Record(c arrangement.Change) error {
	if !c.Alters() {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO change(at, cause) VALUES (?, ?)`, c.At.UnixMilli(), c.Cause)
	if err != nil {
		return err
	}
	change, _ := res.LastInsertId()
	for _, d := range c.Windows {
		if err := apply(tx, change, c.Arr, c.Session, c.At, d); err != nil {
			return err
		}
	}
	for _, d := range c.Apps {
		if err := applyApp(tx, change, d); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// applyApp records one decision about an app's hidden target, one across
// every arrangement.
func applyApp(tx *sql.Tx, change int64, d arrangement.AppDecision) error {
	app, err := appID(tx, d.Seen.Bundle, d.Seen.Name)
	if err != nil {
		return err
	}
	switch d.Kind {
	case arrangement.Adopt:
		if _, err := tx.Exec(`DELETE FROM app_dirty WHERE app_id = ?`, app); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE app_target SET closed_by = ? WHERE app_id = ? AND closed_by IS NULL`, change, app); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO app_target(app_id, hidden, opened_by) VALUES (?, ?, ?)`, app, d.Seen.Hidden, change); err != nil {
			return err
		}
		return appEvent(tx, change, app, "adopted")
	case arrangement.Dirty:
		if _, err := tx.Exec(`INSERT OR IGNORE INTO app_dirty(app_id, progress, since) VALUES (?, 0, ?)`, app, change); err != nil {
			return err
		}
		return appEvent(tx, change, app, "dirty")
	case arrangement.Clean:
		if _, err := tx.Exec(`DELETE FROM app_dirty WHERE app_id = ?`, app); err != nil {
			return err
		}
		return appEvent(tx, change, app, "clean")
	case arrangement.Restore, arrangement.Failed:
		if _, err := tx.Exec(`UPDATE app_dirty SET progress = ? WHERE app_id = ?`, int(arrangement.Attempted), app); err != nil {
			return err
		}
		kind := "restored"
		if d.Kind == arrangement.Failed {
			kind = "failed"
		}
		return appEvent(tx, change, app, kind)
	}
	return fmt.Errorf("app %s: no record for a decision of kind %d", d.Seen.Name, d.Kind)
}

func appEvent(tx *sql.Tx, change, app int64, kind string) error {
	_, err := tx.Exec(`INSERT INTO app_event(change_id, app_id, kind) VALUES (?, ?, ?)`, change, app, kind)
	return err
}

func apply(tx *sql.Tx, change, arr int64, session, at time.Time, d arrangement.Decision) error {
	win := d.Window
	switch d.Kind {
	case arrangement.Adopt:
		if win == 0 {
			var err error
			if win, err = newWindow(tx, session, at, d.Seen); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM dirty WHERE window_id = ? AND arrangement_id = ?`, win, arr); err != nil {
			return err
		}
		if err := place(tx, change, arr, win, d.Seen.Placement); err != nil {
			return err
		}
		return event(tx, change, win, "adopted")
	case arrangement.Dirty:
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dirty(window_id, arrangement_id, progress, since) VALUES (?, ?, 0, ?)`,
			win, arr, change); err != nil {
			return err
		}
		return event(tx, change, win, "dirty")
	case arrangement.Clean:
		if _, err := tx.Exec(`DELETE FROM dirty WHERE window_id = ? AND arrangement_id = ?`, win, arr); err != nil {
			return err
		}
		return event(tx, change, win, "clean")
	case arrangement.Failed:
		left := d.Seen.Placement
		if _, err := tx.Exec(`UPDATE dirty SET progress = ?, left_space = ?, left_fullscreen = ?, left_x = ?, left_y = ?, left_w = ?, left_h = ?
			WHERE window_id = ? AND arrangement_id = ?`, int(arrangement.Attempted),
			left.Space, left.Fullscreen, left.Frame.X, left.Frame.Y, left.Frame.W, left.Frame.H, win, arr); err != nil {
			return err
		}
		return event(tx, change, win, "failed")
	case arrangement.Restore:
		p, ok := d.Progress()
		if !ok {
			return nil
		}
		if _, err := tx.Exec(`UPDATE dirty SET progress = ? WHERE window_id = ? AND arrangement_id = ?`, int(p), win, arr); err != nil {
			return err
		}
		return event(tx, change, win, "restored")
	case arrangement.Unkept:
		// A marked window is never restored, so it is dirty in no arrangement.
		if _, err := tx.Exec(`UPDATE window SET unkept_by = ? WHERE id = ?`, change, win); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM dirty WHERE window_id = ?`, win); err != nil {
			return err
		}
		return event(tx, change, win, "unkept")
	}
	return nil
}

// appID returns the app row for a bundle, or for a name when there is no
// bundle, creating it on first sight.
func appID(tx *sql.Tx, bundle, name string) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT id FROM app WHERE bundle = ?1 AND (?1 <> '' OR name = ?2)`, bundle, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO app(bundle, name) VALUES (?, ?)`, bundle, name)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func newWindow(tx *sql.Tx, session, at time.Time, s arrangement.Seen) (int64, error) {
	app, err := appID(tx, s.Bundle, s.Name)
	if err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO window(app_id, title, first_seen) VALUES (?, ?, ?)`, app, s.Title, at.UnixMilli())
	if err != nil {
		return 0, err
	}
	win, _ := res.LastInsertId()
	_, err = tx.Exec(`INSERT INTO binding(window_id, session, wid) VALUES (?, ?, ?)`, win, session.Unix(), s.Binding)
	return win, err
}

// place closes the window's current placement in the arrangement, if any,
// and opens p. A fullscreen target is opened on its display's fullscreen
// row, created on first use.
func place(tx *sql.Tx, change, arr, win int64, p arrangement.Placement) error {
	if p.Fullscreen != "" {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO space(arrangement_id, key, display, idx, fullscreen) VALUES (?, ?, ?, -1, 1)`,
			arr, placementKey(p), p.Fullscreen); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE placement SET closed_by = ? WHERE window_id = ? AND arrangement_id = ? AND closed_by IS NULL`,
		change, win, arr); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO placement(window_id, arrangement_id, space, x, y, w, h, opened_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		win, arr, placementKey(p), p.Frame.X, p.Frame.Y, p.Frame.W, p.Frame.H, change)
	return err
}

// placementKey is the space column a placement is stored under: its space
// key, or for a fullscreen target its display's fullscreen row. The key is
// written, never parsed: readers take the form from space.fullscreen and the
// display from space.display.
func placementKey(p arrangement.Placement) string {
	if p.Fullscreen != "" {
		return "fullscreen:" + p.Fullscreen
	}
	return p.Space
}

// readPlacement is a stored placement as read back with its space row: the
// fullscreen form on the row's display, or the space and frame.
func readPlacement(space string, fullscreen bool, display string, f layout.Rect) arrangement.Placement {
	if fullscreen {
		return arrangement.FullscreenOn(display)
	}
	return arrangement.Placement{Space: space, Frame: f}
}

func event(tx *sql.Tx, change, win int64, kind string) error {
	_, err := tx.Exec(`INSERT INTO event(change_id, window_id, kind) VALUES (?, ?, ?)`, change, win, kind)
	return err
}

// MarkAllDirty marks dirty, with no restore progress, every window on screen (its id
// in this login session is among live) that has a placement in the
// arrangement and whose record is not marked not standard, and every app of
// a window on screen that has a hidden target. A window that is gone is not
// marked: nothing could clean it.
// It returns how many windows are dirty.
func (s *Store) MarkAllDirty(arr int64, session, at time.Time, cause string, live []uint32) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO change(at, cause) VALUES (?, ?)`, at.UnixMilli(), cause)
	if err != nil {
		return 0, err
	}
	change, _ := res.LastInsertId()
	n := 0
	for _, wid := range live {
		res, err := tx.Exec(`
			INSERT INTO dirty(window_id, arrangement_id, progress, since)
			SELECT p.window_id, p.arrangement_id, 0, ?1
			FROM placement p JOIN binding b ON b.window_id = p.window_id
			WHERE b.session = ?2 AND b.wid = ?3 AND p.arrangement_id = ?4 AND p.closed_by IS NULL
			  AND NOT EXISTS (SELECT 1 FROM window WHERE id = p.window_id AND unkept_by IS NOT NULL)
			ON CONFLICT(window_id, arrangement_id) DO UPDATE SET progress = 0`, change, session.Unix(), wid, arr)
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
		if _, err := tx.Exec(`
			INSERT INTO app_dirty(app_id, progress, since)
			SELECT t.app_id, 0, ?1
			FROM binding b JOIN window w ON w.id = b.window_id
			JOIN app_target t ON t.app_id = w.app_id AND t.closed_by IS NULL
			WHERE b.session = ?2 AND b.wid = ?3
			ON CONFLICT(app_id) DO UPDATE SET progress = 0`, change, session.Unix(), wid); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`UPDATE change SET note = ? WHERE id = ?`, fmt.Sprintf("%d windows dirty", n), change); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// DirtyUntried returns the window-server ids, in this login session, of the
// windows marked dirty in the arrangement that no restore has tried yet.
func (s *Store) DirtyUntried(arr int64, session time.Time) ([]uint32, error) {
	rows, err := s.db.Query(`
		SELECT b.wid FROM dirty d JOIN binding b ON b.window_id = d.window_id
		WHERE d.arrangement_id = ? AND d.progress = 0 AND b.session = ?
		ORDER BY b.wid`, arr, session.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uint32
	for rows.Next() {
		var wid uint32
		if err := rows.Scan(&wid); err != nil {
			return nil, err
		}
		out = append(out, wid)
	}
	return out, rows.Err()
}

// RefreshTitles records the latest title of each seen window bound in this
// login session. A title is identity for later matching, not a placement, so
// this writes no change; an empty title is no identity and leaves the record's.
func (s *Store) RefreshTitles(session time.Time, seen []arrangement.Seen) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, w := range seen {
		if _, err := tx.Exec(`UPDATE window SET title = ?1
			WHERE id = (SELECT window_id FROM binding WHERE session = ?2 AND wid = ?3) AND ?1 <> '' AND title <> ?1`,
			w.Title, session.Unix(), w.Binding); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Stored returns every window as a binding candidate, with its latest
// binding, the logins it missed (the login sessions after its latest binding
// in which a window of its app was bound) and, when it has one, its open
// placement in the arrangement.
func (s *Store) Stored(arr int64) ([]arrangement.Stored, error) {
	rows, err := s.db.Query(`
		SELECT w.id, a.bundle, a.name, w.title,
		       p.space IS NOT NULL, COALESCE(p.space, ''), COALESCE(sp.fullscreen, 0), COALESCE(sp.display, ''),
		       COALESCE(p.x, 0), COALESCE(p.y, 0), COALESCE(p.w, 0), COALESCE(p.h, 0),
		       COALESCE(b.session, 0), COALESCE(b.wid, 0),
		       (SELECT COUNT(DISTINCT b2.session) FROM binding b2 JOIN window w2 ON w2.id = b2.window_id
		         WHERE w2.app_id = w.app_id AND b2.session > COALESCE(b.session, 0))
		FROM window w
		JOIN app a ON a.id = w.app_id
		LEFT JOIN placement p ON p.window_id = w.id AND p.arrangement_id = ?1 AND p.closed_by IS NULL
		LEFT JOIN space sp ON sp.arrangement_id = p.arrangement_id AND sp.key = p.space
		LEFT JOIN binding b ON b.rowid = (SELECT MAX(rowid) FROM binding WHERE window_id = w.id)
		ORDER BY w.id`, arr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []arrangement.Stored
	for rows.Next() {
		var o arrangement.Stored
		var space, display string
		var fullscreen bool
		var f layout.Rect
		if err := rows.Scan(&o.Window, &o.Bundle, &o.Name, &o.Title, &o.Placed, &space, &fullscreen, &display, &f.X, &f.Y, &f.W, &f.H,
			&o.Session, &o.Binding, &o.Missed); err != nil {
			return nil, err
		}
		o.Placement = readPlacement(space, fullscreen, display, f)
		out = append(out, o)
	}
	return out, rows.Err()
}

// RecordLogin records the apps that had a window at a login's first reconciliation.
// A login session is recorded once per app however often it is recorded.
func (s *Store) RecordLogin(session time.Time, apps []arrangement.App) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, a := range apps {
		id, err := appID(tx, a.Bundle, a.Name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO app_login(app_id, session) VALUES (?, ?)`, id, session.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecordQuit records the windows app a quit with (DESIGN.md, App): of the
// window-server ids that ended just before its running app terminated at at,
// those bound in session to a window of the app. They replace the app's
// earlier quit; ids bound to none of its windows change nothing. It returns
// how many windows the app quit with.
func (s *Store) RecordQuit(a arrangement.App, session, at time.Time, ended []uint32) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var app int64
	var wins []int64
	for _, wid := range ended {
		var win, id int64
		err := tx.QueryRow(`SELECT b.window_id, w.app_id FROM binding b
			JOIN window w ON w.id = b.window_id JOIN app ON app.id = w.app_id
			WHERE b.session = ?3 AND b.wid = ?4 AND app.bundle = ?1 AND (?1 <> '' OR app.name = ?2)`,
			a.Bundle, a.Name, session.Unix(), wid).Scan(&win, &id)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return 0, err
		}
		app, wins = id, append(wins, win)
	}
	if len(wins) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(`DELETE FROM quit_window WHERE app_id = ?`, app); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO app_quit(app_id, session, at, relaunched) VALUES (?, ?, ?, NULL)`,
		app, session.Unix(), at.UnixMilli()); err != nil {
		return 0, err
	}
	for _, win := range wins {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO quit_window(app_id, window_id) VALUES (?, ?)`, app, win); err != nil {
			return 0, err
		}
	}
	return len(wins), tx.Commit()
}

// Relaunched records a launch of app a at at as its relaunch when it is the
// app's first launch after its quit in the same login session (DESIGN.md,
// App); any other launch changes nothing.
func (s *Store) Relaunched(a arrangement.App, session, at time.Time) error {
	_, err := s.db.Exec(`UPDATE app_quit SET relaunched = ?3
		WHERE relaunched IS NULL AND session = ?4 AND at <= ?3
		  AND app_id IN (SELECT id FROM app WHERE bundle = ?1 AND (?1 <> '' OR name = ?2))`,
		a.Bundle, a.Name, at.UnixMilli(), session.Unix())
	return err
}

// QuitWithRelaunchedSince is the windows their apps quit with, for the apps
// relaunched in session at or after since.
func (s *Store) QuitWithRelaunchedSince(session, since time.Time) (map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT q.window_id FROM quit_window q JOIN app_quit a ON a.app_id = q.app_id
		WHERE a.session = ? AND a.relaunched >= ?`, session.Unix(), since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var win int64
		if err := rows.Scan(&win); err != nil {
			return nil, err
		}
		out[win] = true
	}
	return out, rows.Err()
}

// PresentWithin is how long after a login's first reconciliation a window still
// makes its app present at the login (DESIGN.md, App).
const PresentWithin = 5 * time.Minute

// FirstReconcileOfLogin reports whether nothing has been recorded for a login
// session yet: no app's login and no binding.
func (s *Store) FirstReconcileOfLogin(session time.Time) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM app_login WHERE session = ?1) + (SELECT COUNT(*) FROM binding WHERE session = ?1)`, session.Unix()).Scan(&n)
	return n == 0, err
}

// Managed reports whether an app has had windows at two or more logins. The
// config file's unmanaged list is the agent's to apply.
func (s *Store) Managed(a arrangement.App) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM app_login l JOIN app ON app.id = l.app_id
		WHERE app.bundle = ?1 AND (?1 <> '' OR app.name = ?2)`, a.Bundle, a.Name).Scan(&n)
	return n >= 2, err
}

// AppCount is an app with the number of logins it was present at and of its
// window records.
type AppCount struct {
	arrangement.App
	Logins, Windows int
}

// AppRecords lists every app with its counts, by name.
func (s *Store) AppRecords() ([]AppCount, error) {
	rows, err := s.db.Query(`SELECT bundle, name,
		  (SELECT COUNT(*) FROM app_login l WHERE l.app_id = app.id),
		  (SELECT COUNT(*) FROM window w WHERE w.app_id = app.id)
		FROM app ORDER BY name COLLATE NOCASE, bundle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppCount
	for rows.Next() {
		var a AppCount
		if err := rows.Scan(&a.Bundle, &a.Name, &a.Logins, &a.Windows); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAppRecords deletes an app's window records with their dirty marks,
// events, placements, bindings and quits, and reports how many windows it deleted.
func (s *Store) DeleteAppRecords(a arrangement.App) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	wins := `SELECT w.id FROM window w JOIN app ON app.id = w.app_id
		WHERE app.bundle = ?1 AND (?1 <> '' OR app.name = ?2)`
	for _, q := range []string{
		`DELETE FROM quit_window WHERE window_id IN (` + wins + `)`,
		`DELETE FROM dirty WHERE window_id IN (` + wins + `)`,
		`DELETE FROM event WHERE window_id IN (` + wins + `)`,
		`DELETE FROM placement WHERE window_id IN (` + wins + `)`,
		`DELETE FROM binding WHERE window_id IN (` + wins + `)`,
	} {
		if _, err := tx.Exec(q, a.Bundle, a.Name); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`DELETE FROM window WHERE id IN (`+wins+`)`, a.Bundle, a.Name)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// Bound pairs a stored window with the fresh window that recreates it.
type Bound struct {
	Window int64
	Seen   arrangement.Seen
}

// Bind gives stored windows their fresh ids and marks dirty each with a
// placement in the arrangement, unless its record is marked not standard.
func (s *Store) Bind(arr int64, session, at time.Time, cause string, bound []Bound) error {
	if len(bound) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO change(at, cause, note) VALUES (?, ?, ?)`, at.UnixMilli(), cause, fmt.Sprintf("%d windows bound", len(bound)))
	if err != nil {
		return err
	}
	change, _ := res.LastInsertId()
	for _, b := range bound {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO binding(window_id, session, wid) VALUES (?, ?, ?)`,
			b.Window, session.Unix(), b.Seen.Binding); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE window SET title = ?1 WHERE id = ?2 AND ?1 <> ''`, b.Seen.Title, b.Window); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dirty(window_id, arrangement_id, progress, since)
			SELECT ?1, ?2, 0, ?3 WHERE EXISTS (SELECT 1 FROM placement WHERE window_id = ?1 AND arrangement_id = ?2 AND closed_by IS NULL)
			  AND NOT EXISTS (SELECT 1 FROM window WHERE id = ?1 AND unkept_by IS NOT NULL)
			ON CONFLICT(window_id, arrangement_id) DO UPDATE SET progress = 0`, b.Window, arr, change); err != nil {
			return err
		}
		if err := event(tx, change, b.Window, "bound"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Event is what a change did to one window or app. From and To are the
// placement versions the change closed and opened for a window, when it did;
// FromHidden and ToHidden the hidden-target versions it closed and opened for
// an app (OfApp), when it did.
type Event struct {
	Kind                 string
	App, Title           string
	From, To             *arrangement.Placement
	OfApp                bool
	FromHidden, ToHidden *bool
}

// Entry is one change in the journal.
type Entry struct {
	ID     int64
	At     time.Time
	Cause  string
	Note   string
	Events []Event
}

// Journal returns the latest changes, oldest first.
func (s *Store) Journal(last int) ([]Entry, error) {
	rows, err := s.db.Query(`SELECT id, at, cause, note FROM change ORDER BY id DESC LIMIT ?`, last)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for rows.Next() {
		var e Entry
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Cause, &e.Note); err != nil {
			rows.Close()
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	for i := range out {
		if out[i].Events, err = s.events(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) events(change int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT e.kind, a.name, w.title, e.window_id FROM event e JOIN window w ON w.id = e.window_id
		JOIN app a ON a.id = w.app_id WHERE e.change_id = ? ORDER BY e.id`, change)
	if err != nil {
		return nil, err
	}
	var out []Event
	var wins []int64
	for rows.Next() {
		var e Event
		var win int64
		if err := rows.Scan(&e.Kind, &e.App, &e.Title, &win); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, e)
		wins = append(wins, win)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].From, err = s.version(`closed_by`, change, wins[i]); err != nil {
			return nil, err
		}
		if out[i].To, err = s.version(`opened_by`, change, wins[i]); err != nil {
			return nil, err
		}
	}
	apps, err := s.appEvents(change)
	if err != nil {
		return nil, err
	}
	return append(out, apps...), nil
}

// appEvents are a change's events about apps, each with the hidden targets
// the change closed and opened.
func (s *Store) appEvents(change int64) ([]Event, error) {
	rows, err := s.db.Query(`SELECT e.kind, a.name, e.app_id FROM app_event e JOIN app a ON a.id = e.app_id
		WHERE e.change_id = ? ORDER BY e.id`, change)
	if err != nil {
		return nil, err
	}
	var out []Event
	var apps []int64
	for rows.Next() {
		e := Event{OfApp: true}
		var app int64
		if err := rows.Scan(&e.Kind, &e.App, &app); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, e)
		apps = append(apps, app)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].FromHidden, err = s.hiddenVersion(`closed_by`, change, apps[i]); err != nil {
			return nil, err
		}
		if out[i].ToHidden, err = s.hiddenVersion(`opened_by`, change, apps[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// hiddenVersion returns the hidden target of an app that a change closed or
// opened (column is closed_by or opened_by), or nil.
func (s *Store) hiddenVersion(column string, change, app int64) (*bool, error) {
	var hidden bool
	err := s.db.QueryRow(`SELECT hidden FROM app_target WHERE app_id = ? AND `+column+` = ?`, app, change).Scan(&hidden)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &hidden, nil
}

// version returns the placement of a window that a change closed or opened
// (column is closed_by or opened_by), or nil.
func (s *Store) version(column string, change, win int64) (*arrangement.Placement, error) {
	var space, display string
	var fullscreen bool
	var f layout.Rect
	err := s.db.QueryRow(`SELECT p.space, COALESCE(sp.fullscreen, 0), COALESCE(sp.display, ''), p.x, p.y, p.w, p.h FROM placement p
		LEFT JOIN space sp ON sp.arrangement_id = p.arrangement_id AND sp.key = p.space
		WHERE p.window_id = ? AND p.`+column+` = ?`, win, change).
		Scan(&space, &fullscreen, &display, &f.X, &f.Y, &f.W, &f.H)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := readPlacement(space, fullscreen, display, f)
	return &p, nil
}

// Undo reverts a change: the placements and hidden targets it opened and the
// not-standard marks it set. A window whose placement from that change is
// still current gets back the one the change closed, or none if it had none,
// and is dirty so the agent restores it there, unless its record is marked
// not standard: a marked window is never restored. An app whose hidden target
// from that change is still current gets back the one the change closed, or
// none, and is dirty. A window or app whose target has changed again since is
// skipped. A window whose mark is still the change's is unmarked and dirty in
// every arrangement it has a target in, so the agent reconciles it again. An
// undo that reverts nothing writes nothing.
func (s *Store) Undo(change int64, at time.Time) (reverted, skipped int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM change WHERE id = ?`, change).Scan(&exists); err != nil {
		return 0, 0, err
	}
	if exists == 0 {
		return 0, 0, fmt.Errorf("no change %d", change)
	}
	type version struct {
		id, win, arr int64
		current      bool
	}
	rows, err := tx.Query(`SELECT id, window_id, arrangement_id, closed_by IS NULL FROM placement WHERE opened_by = ?`, change)
	if err != nil {
		return 0, 0, err
	}
	var vs []version
	for rows.Next() {
		var v version
		if err := rows.Scan(&v.id, &v.win, &v.arr, &v.current); err != nil {
			rows.Close()
			return 0, 0, err
		}
		vs = append(vs, v)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	type appVersion struct {
		id, app int64
		current bool
	}
	rows, err = tx.Query(`SELECT id, app_id, closed_by IS NULL FROM app_target WHERE opened_by = ? ORDER BY id`, change)
	if err != nil {
		return 0, 0, err
	}
	var avs []appVersion
	for rows.Next() {
		var v appVersion
		if err := rows.Scan(&v.id, &v.app, &v.current); err != nil {
			rows.Close()
			return 0, 0, err
		}
		avs = append(avs, v)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	rows, err = tx.Query(`SELECT id FROM window WHERE unkept_by = ? ORDER BY id`, change)
	if err != nil {
		return 0, 0, err
	}
	var marked []int64
	for rows.Next() {
		var win int64
		if err := rows.Scan(&win); err != nil {
			rows.Close()
			return 0, 0, err
		}
		marked = append(marked, win)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	var undo int64
	begin := func() error {
		if undo != 0 {
			return nil
		}
		res, err := tx.Exec(`INSERT INTO change(at, cause, note) VALUES (?, 'undo', ?)`, at.UnixMilli(), fmt.Sprintf("of change %d", change))
		if err != nil {
			return err
		}
		undo, _ = res.LastInsertId()
		return nil
	}
	for _, v := range vs {
		if !v.current {
			skipped++
			continue
		}
		if err := begin(); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`UPDATE placement SET closed_by = ? WHERE id = ?`, undo, v.id); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO placement(window_id, arrangement_id, space, x, y, w, h, opened_by)
			SELECT window_id, arrangement_id, space, x, y, w, h, ? FROM placement
			WHERE window_id = ? AND arrangement_id = ? AND closed_by = ?`, undo, v.win, v.arr, change); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO dirty(window_id, arrangement_id, progress, since)
			SELECT ?1, ?2, 0, ?3 WHERE NOT EXISTS (SELECT 1 FROM window WHERE id = ?1 AND unkept_by IS NOT NULL)
			ON CONFLICT(window_id, arrangement_id) DO UPDATE SET progress = 0`, v.win, v.arr, undo); err != nil {
			return 0, 0, err
		}
		if err := event(tx, undo, v.win, "undone"); err != nil {
			return 0, 0, err
		}
		reverted++
	}
	for _, v := range avs {
		if !v.current {
			skipped++
			continue
		}
		if err := begin(); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`UPDATE app_target SET closed_by = ? WHERE id = ?`, undo, v.id); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO app_target(app_id, hidden, opened_by)
			SELECT app_id, hidden, ? FROM app_target WHERE app_id = ? AND closed_by = ?`, undo, v.app, change); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO app_dirty(app_id, progress, since) VALUES (?, 0, ?)
			ON CONFLICT(app_id) DO UPDATE SET progress = 0`, v.app, undo); err != nil {
			return 0, 0, err
		}
		if err := appEvent(tx, undo, v.app, "undone"); err != nil {
			return 0, 0, err
		}
		reverted++
	}
	for _, win := range marked {
		if err := begin(); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`UPDATE window SET unkept_by = NULL WHERE id = ?`, win); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO dirty(window_id, arrangement_id, progress, since)
			SELECT window_id, arrangement_id, 0, ?1 FROM placement WHERE window_id = ?2 AND closed_by IS NULL
			ON CONFLICT(window_id, arrangement_id) DO UPDATE SET progress = 0`, undo, win); err != nil {
			return 0, 0, err
		}
		if err := event(tx, undo, win, "undone"); err != nil {
			return 0, 0, err
		}
		reverted++
	}
	if reverted == 0 {
		return 0, skipped, nil
	}
	return reverted, skipped, tx.Commit()
}

// Prune deletes history older than the cutoff: windows last bound before it
// whose app has keep windows bound more recently, never a window bound in the
// current login session; closed placement and hidden-target versions whose
// closing change predates it, the events of changes that old, and changes
// nothing refers to any more. It returns the number of closed versions
// deleted, placements and hidden targets.
func (s *Store) Prune(cutoff, session time.Time, keep int) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ms, sec := cutoff.UnixMilli(), cutoff.Unix()
	gone := `SELECT r.id FROM (
		SELECT w.id, w.first_seen,
		       (SELECT MAX(session) FROM binding b WHERE b.window_id = w.id) AS last,
		       ROW_NUMBER() OVER (PARTITION BY w.app_id
		         ORDER BY (SELECT MAX(session) FROM binding b WHERE b.window_id = w.id) DESC, w.id DESC) AS rank
		FROM window w) r
		WHERE r.first_seen < ?1 AND COALESCE(r.last, 0) < ?3 AND r.rank > ?4
		  AND NOT EXISTS (SELECT 1 FROM binding b WHERE b.window_id = r.id AND b.session = ?2)`
	for _, q := range []string{
		`DELETE FROM quit_window WHERE window_id IN (` + gone + `)`,
		`DELETE FROM dirty WHERE window_id IN (` + gone + `)`,
		`DELETE FROM event WHERE window_id IN (` + gone + `)`,
		`DELETE FROM placement WHERE window_id IN (` + gone + `)`,
		`DELETE FROM binding WHERE window_id IN (` + gone + `)`,
	} {
		if _, err := tx.Exec(q, ms, session.Unix(), sec, keep); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM window WHERE id IN (`+gone+`) AND NOT EXISTS (SELECT 1 FROM binding b WHERE b.window_id = window.id)`, ms, session.Unix(), sec, keep); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM placement WHERE closed_by IN (SELECT id FROM change WHERE at < ?)`, ms)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	res, err = tx.Exec(`DELETE FROM app_target WHERE closed_by IN (SELECT id FROM change WHERE at < ?)`, ms)
	if err != nil {
		return 0, err
	}
	na, _ := res.RowsAffected()
	n += na
	if _, err := tx.Exec(`DELETE FROM event WHERE change_id IN (SELECT id FROM change WHERE at < ?)`, ms); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM app_event WHERE change_id IN (SELECT id FROM change WHERE at < ?)`, ms); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM change WHERE at < ?
		AND id NOT IN (SELECT opened_by FROM placement)
		AND id NOT IN (SELECT closed_by FROM placement WHERE closed_by IS NOT NULL)
		AND id NOT IN (SELECT since FROM dirty)
		AND id NOT IN (SELECT change_id FROM event)
		AND id NOT IN (SELECT unkept_by FROM window WHERE unkept_by IS NOT NULL)
		AND id NOT IN (SELECT opened_by FROM app_target)
		AND id NOT IN (SELECT closed_by FROM app_target WHERE closed_by IS NOT NULL)
		AND id NOT IN (SELECT since FROM app_dirty)
		AND id NOT IN (SELECT change_id FROM app_event)`, ms); err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// Raw is one event of the agent's stream as journaled.
type Raw struct {
	ID      int64
	At      time.Time
	Kind    string
	Payload string // JSON
}

// RecordStream appends events to the stream in one transaction.
func (s *Store) RecordStream(rows []Raw) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT INTO stream(at, kind, payload) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, r := range rows {
		if _, err := st.Exec(r.At.UnixMilli(), r.Kind, r.Payload); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Stream reads events oldest first: the last n (0 for all) at or after
// since (zero for no bound), of the given kinds (none for all).
func (s *Store) Stream(last int, since time.Time, kinds ...string) ([]Raw, error) {
	q := `SELECT id, at, kind, payload FROM stream WHERE at >= ?`
	var lower int64
	if !since.IsZero() {
		lower = since.UnixMilli()
	}
	args := []any{lower}
	if len(kinds) > 0 {
		q += ` AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	q += ` ORDER BY id DESC`
	if last > 0 {
		q += ` LIMIT ?`
		args = append(args, last)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Raw
	for rows.Next() {
		var r Raw
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Kind, &r.Payload); err != nil {
			return nil, err
		}
		r.At = time.UnixMilli(at)
		out = append(out, r)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// PruneStream deletes events before cutoff and reports how many.
func (s *Store) PruneStream(cutoff time.Time) (int, error) {
	res, err := s.db.Exec(`DELETE FROM stream WHERE at < ?`, cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Target is a window's current placement in one arrangement.
type Target struct {
	Arrangement int64
	DisplaySet  string
	arrangement.Placement
	Since    time.Time // when the placement was opened
	Change   int64     // the change that opened it
	Dirty    bool
	Progress arrangement.Progress
}

// WindowRecord is one window as the store knows it.
type WindowRecord struct {
	Window             int64
	App, Bundle, Title string
	FirstSeen          time.Time
	Targets            []Target
	UnkeptBy           int64 // the change that marked the record not standard, 0 when unmarked
}

// Binding is one login session's window-server id for a window.
type Binding struct {
	Session time.Time
	WID     uint32
}

// AppTarget is app a's hidden target with its dirty mark; Targeted is false
// while it has none.
func (s *Store) AppTarget(a arrangement.App) (arrangement.AppRecorded, error) {
	r := arrangement.AppRecorded{App: a}
	var hidden sql.NullBool
	var progress sql.NullInt64
	err := s.db.QueryRow(`SELECT t.hidden, d.progress FROM app
		LEFT JOIN app_target t ON t.app_id = app.id AND t.closed_by IS NULL
		LEFT JOIN app_dirty d ON d.app_id = app.id
		WHERE app.bundle = ?1 AND (?1 <> '' OR app.name = ?2)`, a.Bundle, a.Name).Scan(&hidden, &progress)
	if err == sql.ErrNoRows {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	r.Targeted, r.Hidden = hidden.Valid, hidden.Bool
	if progress.Valid {
		r.Dirty, r.Progress = true, arrangement.Progress(progress.Int64)
	}
	return r, nil
}

// DirtyUntriedApps returns the apps marked dirty that no restore has tried
// yet.
func (s *Store) DirtyUntriedApps() ([]arrangement.App, error) {
	rows, err := s.db.Query(`SELECT a.bundle, a.name FROM app_dirty d JOIN app a ON a.id = d.app_id
		WHERE d.progress = 0 ORDER BY a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []arrangement.App
	for rows.Next() {
		var a arrangement.App
		if err := rows.Scan(&a.Bundle, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Step is one decision about a window: its change's time and cause, the
// event kind, and the placement the change opened for the window, if any.
type Step struct {
	At     time.Time
	Change int64
	Cause  string
	Kind   string
	Opened *arrangement.Placement
}

// WindowByBinding is the window bound to wid in session, 0 when none.
func (s *Store) WindowByBinding(session time.Time, wid uint32) (int64, error) {
	var win int64
	err := s.db.QueryRow(`SELECT window_id FROM binding WHERE session = ? AND wid = ?`, session.Unix(), wid).Scan(&win)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return win, err
}

// Window is a window's record with its current targets, one per arrangement.
func (s *Store) Window(win int64) (WindowRecord, error) {
	var r WindowRecord
	var first int64
	err := s.db.QueryRow(`SELECT w.id, a.name, a.bundle, w.title, w.first_seen, COALESCE(w.unkept_by, 0) FROM window w JOIN app a ON a.id = w.app_id WHERE w.id = ?`, win).
		Scan(&r.Window, &r.App, &r.Bundle, &r.Title, &first, &r.UnkeptBy)
	if err == sql.ErrNoRows {
		return r, fmt.Errorf("no window %d", win)
	}
	if err != nil {
		return r, err
	}
	r.FirstSeen = time.UnixMilli(first)
	rows, err := s.db.Query(`
		SELECT p.arrangement_id, ar.display_set, p.space, COALESCE(sp.fullscreen, 0), COALESCE(sp.display, ''), p.x, p.y, p.w, p.h, c.at, c.id, d.progress
		FROM placement p JOIN arrangement ar ON ar.id = p.arrangement_id JOIN change c ON c.id = p.opened_by
		LEFT JOIN space sp ON sp.arrangement_id = p.arrangement_id AND sp.key = p.space
		LEFT JOIN dirty d ON d.window_id = p.window_id AND d.arrangement_id = p.arrangement_id
		WHERE p.window_id = ? AND p.closed_by IS NULL ORDER BY p.arrangement_id`, win)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var t Target
		var at int64
		var progress sql.NullInt64
		var space, display string
		var fullscreen bool
		var f layout.Rect
		if err := rows.Scan(&t.Arrangement, &t.DisplaySet, &space, &fullscreen, &display, &f.X, &f.Y, &f.W, &f.H, &at, &t.Change, &progress); err != nil {
			return r, err
		}
		t.Placement = readPlacement(space, fullscreen, display, f)
		t.Since = time.UnixMilli(at)
		if progress.Valid {
			t.Dirty, t.Progress = true, arrangement.Progress(progress.Int64)
		}
		r.Targets = append(r.Targets, t)
	}
	return r, rows.Err()
}

// Bindings lists the login sessions and window-server ids a window has
// carried, oldest first.
func (s *Store) Bindings(win int64) ([]Binding, error) {
	rows, err := s.db.Query(`SELECT session, wid FROM binding WHERE window_id = ? ORDER BY session, rowid`, win)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		var session int64
		if err := rows.Scan(&session, &b.WID); err != nil {
			return nil, err
		}
		b.Session = time.Unix(session, 0)
		out = append(out, b)
	}
	return out, rows.Err()
}

// History lists the last decisions about a window, oldest first.
func (s *Store) History(win int64, last int) ([]Step, error) {
	rows, err := s.db.Query(`
		SELECT c.id, c.at, c.cause, e.kind, p.space, COALESCE(sp.fullscreen, 0), COALESCE(sp.display, ''), p.x, p.y, p.w, p.h
		FROM event e JOIN change c ON c.id = e.change_id
		LEFT JOIN placement p ON p.window_id = e.window_id AND p.opened_by = c.id
		LEFT JOIN space sp ON sp.arrangement_id = p.arrangement_id AND sp.key = p.space
		WHERE e.window_id = ? ORDER BY e.id DESC LIMIT ?`, win, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		var st Step
		var at int64
		var space sql.NullString
		var fullscreen bool
		var display string
		var x, y, w, h sql.NullFloat64
		if err := rows.Scan(&st.Change, &at, &st.Cause, &st.Kind, &space, &fullscreen, &display, &x, &y, &w, &h); err != nil {
			return nil, err
		}
		st.At = time.UnixMilli(at)
		if space.Valid {
			p := readPlacement(space.String, fullscreen, display, layout.Rect{X: x.Float64, Y: y.Float64, W: w.Float64, H: h.Float64})
			st.Opened = &p
		}
		out = append(out, st)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}
