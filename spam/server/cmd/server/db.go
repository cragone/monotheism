package main

import (
	"database/sql"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
  pubkey       TEXT PRIMARY KEY,
  username     TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name TEXT NOT NULL DEFAULT '',
  bio          TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS posts (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  author     TEXT NOT NULL REFERENCES users(pubkey),
  parent_id  INTEGER REFERENCES posts(id) ON DELETE CASCADE,
  body       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS posts_parent ON posts(parent_id);
CREATE INDEX IF NOT EXISTS posts_author ON posts(author, id DESC);
CREATE TABLE IF NOT EXISTS likes (
  post_id INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
  pubkey  TEXT NOT NULL,
  PRIMARY KEY (post_id, pubkey)
);
CREATE TABLE IF NOT EXISTS follows (
  follower TEXT NOT NULL,
  followee TEXT NOT NULL,
  PRIMARY KEY (follower, followee)
);
`

const fedSchema = `
CREATE UNIQUE INDEX IF NOT EXISTS posts_uid ON posts(uid);
CREATE TABLE IF NOT EXISTS dislikes (
  post_id INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
  pubkey  TEXT NOT NULL,
  sig     TEXT NOT NULL DEFAULT '',
  ts      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (post_id, pubkey)
);
CREATE INDEX IF NOT EXISTS posts_parent_uid ON posts(parent_uid);
CREATE TABLE IF NOT EXISTS tombstones (
  uid    TEXT PRIMARY KEY,
  author TEXT NOT NULL,
  ts     INTEGER NOT NULL,
  sig    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS tombstones_author ON tombstones(author, ts);
CREATE TABLE IF NOT EXISTS remote_cursors (
  pubkey  TEXT PRIMARY KEY,
  cursor  INTEGER NOT NULL DEFAULT 0,
  last_ok INTEGER,
  fails   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS deliveries (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  host       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  next_at    INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
`

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	cols := [][3]string{
		{"users", "avatar_updated_at", "INTEGER NOT NULL DEFAULT 0"},
		// federation: signed profile + where the account lives
		{"users", "home", "TEXT NOT NULL DEFAULT ''"},
		{"users", "seq", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "pts", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "sig", "TEXT NOT NULL DEFAULT ''"},
		{"users", "remote", "INTEGER NOT NULL DEFAULT 0"},
		// signed posts (legacy rows keep uid NULL and stay local-only)
		{"posts", "uid", "TEXT"},
		{"posts", "parent_uid", "TEXT NOT NULL DEFAULT ''"},
		{"posts", "sig", "TEXT NOT NULL DEFAULT ''"},
		{"likes", "sig", "TEXT NOT NULL DEFAULT ''"},
		{"likes", "ts", "INTEGER NOT NULL DEFAULT 0"},
		{"follows", "sig", "TEXT NOT NULL DEFAULT ''"},
		{"follows", "ts", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if err := addColumnIfMissing(db, c[0], c[1], c[2]); err != nil {
			return nil, err
		}
	}
	if _, err := db.Exec(fedSchema); err != nil {
		return nil, err
	}
	return db, nil
}

// addColumnIfMissing adds col to table if it isn't already there. SQLite has
// no ADD COLUMN IF NOT EXISTS, and this schema has no migration framework, so
// this keeps startup idempotent the same way the CREATE TABLE statements are.
func addColumnIfMissing(db *sql.DB, table, col, decl string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == col {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` ` + decl)
	return err
}
