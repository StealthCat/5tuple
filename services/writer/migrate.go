package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

type migration struct {
	name, checksum string
	statements     []string
}

func readMigrations(files fs.FS) ([]migration, error) {
	names, err := fs.Glob(files, "migrations/*.sql") // sorted
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, name := range names {
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		text := strings.ReplaceAll(string(b), "\r\n", "\n") // same checksum in a CRLF checkout
		m := migration{name: strings.TrimPrefix(name, "migrations/"), checksum: fmt.Sprintf("%x", sha256.Sum256([]byte(text)))}
		for _, s := range strings.Split(text, ";\n") {
			if s = strings.TrimSpace(s); s != "" {
				m.statements = append(m.statements, s)
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// migrate applies what is missing. ClickHouse has no transactions for DDL, so a
// migration interrupted halfway is run again from its start. Every statement
// must therefore be repeatable.
func migrate(ctx context.Context, db *client, migrations []migration) (applied []string, err error) {
	for _, s := range []string{
		"CREATE DATABASE IF NOT EXISTS flowwatch",
		`CREATE TABLE IF NOT EXISTS flowwatch.migrations (name String, checksum String, applied_at DateTime('UTC') DEFAULT now())
			ENGINE = ReplacingMergeTree ORDER BY name`,
	} {
		if err := db.exec(ctx, s, nil); err != nil {
			return nil, err
		}
	}
	type entry struct{ Name, Checksum string }
	rows, err := query[entry](ctx, db, "SELECT name AS Name, checksum AS Checksum FROM flowwatch.migrations FINAL ORDER BY name", nil)
	if err != nil {
		return nil, err
	}
	if len(rows) > len(migrations) {
		return nil, errors.New("the database is newer than this program")
	}
	for i, r := range rows {
		if m := migrations[i]; r.Name != m.name || r.Checksum != m.checksum {
			return nil, fmt.Errorf("applied migration %s differs from this program's %s", r.Name, m.name)
		}
	}
	for _, m := range migrations[len(rows):] {
		for i, s := range m.statements {
			if err := db.exec(ctx, s, nil); err != nil {
				return applied, fmt.Errorf("%s, statement %d: %w", m.name, i+1, err)
			}
		}
		if err := db.exec(ctx, "INSERT INTO flowwatch.migrations (name, checksum) SELECT {name:String}, {checksum:String}",
			params{"name": m.name, "checksum": m.checksum}); err != nil {
			return applied, err
		}
		applied = append(applied, m.name)
	}
	return applied, nil
}
