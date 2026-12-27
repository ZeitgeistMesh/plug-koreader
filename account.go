package main

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"xf/controller/pkg/dblib"
	"xf/controller/pkg/userpurge"
)

// account.go: what deleting an account takes from reader. It is asked through controller/pkg/userpurge, on billing's
// signed order; reader.user.purge is not in the manifest and dispatch never sees it.
//
//	the pairing codes and device tokens made for them, so their devices are signed out
//	the files fetched from their book server and still cached
//	every document: books, reading events and progress, cards, devices, their book server and its catalog, settings
//
// Team-mates see the books and cards that stand in a team's workspace, so for those, and nothing else,
// userpurge.KeepTeamWork says whether they are deleted or kept without the name.

// openDeletion opens the record of who is deleted and makes the database refuse to write for them.
func (a *app) openDeletion(ctx context.Context) (*userpurge.Spec, error) {
	if a.db == nil || a.files == nil {
		return nil, errors.New("a store is not open")
	}
	db := a.db
	closed, err := userpurge.NewClosedTable(db, "reader")
	if err != nil {
		return nil, err
	}
	if err := closed.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	if err := closed.Guard(ctx, "dblib_documents", "subject", "workspace"); err != nil {
		return nil, err
	}
	a.closed = closed
	return &userpurge.Spec{App: "reader", Close: closed.Close,
		Stores: []userpurge.Store{
			pairings(db),
			// The files first: the documents say where they are.
			a.cachedBooks(db),
			userpurge.SharedDocuments(db, collBooks, collCards),
		}}, nil
}

// pairings is the codes and token records, which stand under one system tenant and name their person inside.
func pairings(db *sql.DB) userpurge.Store {
	const theirs = `collection IN ('` + collPairCodes + `','` + collTokens + `') AND lower(btrim(doc->>'Subject')) = $1`
	return userpurge.Store{Name: "device pairings",
		Count: func(ctx context.Context, holder string) (n int, err error) {
			if err := userpurge.SeesEveryRow(ctx, db, "dblib_documents"); err != nil {
				return 0, err
			}
			err = db.QueryRowContext(ctx, `SELECT count(*) FROM dblib_documents WHERE `+theirs, holder).Scan(&n)
			return n, err
		},
		Delete: func(ctx context.Context, holder string) error {
			if err := userpurge.SeesEveryRow(ctx, db, "dblib_documents"); err != nil {
				return err
			}
			_, err := db.ExecContext(ctx, `DELETE FROM dblib_documents WHERE `+theirs, holder)
			return err
		}}
}

// cachedBooks is the cache directory of each workspace they have something in. The cache is emptied after a day in
// any case.
func (a *app) cachedBooks(db *sql.DB) userpurge.Store {
	each := func(ctx context.Context, holder string, fn func(path string) error) error {
		if err := userpurge.SeesEveryRow(ctx, db, "dblib_documents"); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx,
			`SELECT DISTINCT workspace, subject FROM dblib_documents WHERE lower(btrim(subject)) = $1`, holder)
		if err != nil {
			return err
		}
		defer rows.Close()
		var dirs []string
		for rows.Next() {
			var tk dblib.TenantKey
			if err := rows.Scan(&tk.Workspace, &tk.Subject); err != nil {
				return err
			}
			dirs = append(dirs, filepath.Join(a.files.dir, tenantDir(tk)))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, dir := range dirs {
			if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			if err := fn(dir); err != nil {
				return err
			}
		}
		return nil
	}
	return userpurge.Store{Name: "cached books",
		Count: func(ctx context.Context, holder string) (n int, err error) {
			err = each(ctx, holder, func(string) error { n++; return nil })
			return n, err
		},
		Delete: func(ctx context.Context, holder string) error {
			a.files.mu.Lock()
			defer a.files.mu.Unlock()
			return each(ctx, holder, os.RemoveAll)
		}}
}
