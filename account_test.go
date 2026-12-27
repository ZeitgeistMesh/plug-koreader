package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"xf/controller/pkg/dblib"
	"xf/controller/pkg/userpurge/purgetest"
)

// Everything of a person's is gone after billing's order, cached files too, and the other person's is as it was.
func TestDeletingAPersonLeavesNothingBehind(t *testing.T) {
	ctx := context.Background()
	dsn, db := purgetest.Schema(t, "PLUG_READER_TEST_POSTGRES_URL")
	pg, err := dblib.OpenPostgres(ctx, dblib.PostgresOptions{DSN: dsn, MaxOpenConns: 3})
	dblib.RequirePG(t, err)
	t.Cleanup(func() { _ = pg.Close() })
	tokens, err := dblib.NewPostgresDocStore[TokenRef](ctx, pg, collTokens)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: pg.DB(), tokens: tokens, files: newFileCache(t.TempDir(), 1<<20, time.Hour, 1<<20)}
	spec, err := a.openDeletion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cached := map[string]string{}
	write := func(ctx context.Context, who, other purgetest.Person) error {
		m, own := who.Marker, dblib.PersonalWorkspace(who.Holder)
		for _, workspace := range []string{own, "team-1"} {
			for _, collection := range []string{collBooks, collCards, collDevices, collEvents, collSource, collCatalog,
				collCatalogChunk, collProgress, collMorning, "idempotency"} {
				if _, err := db.ExecContext(ctx, `INSERT INTO dblib_documents (collection, workspace, id, subject, account, doc)
					VALUES ($1,$2,$3,$4,$4,$5)`, collection, workspace, m+workspace, who.Holder, `{"Text":"`+m+`"}`); err != nil {
					return err
				}
			}
			dir := filepath.Join(a.files.dir, tenantDir(dblib.TenantKey{Workspace: workspace, Subject: who.Holder}))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "book.epub"), []byte(m), 0o600); err != nil {
				return err
			}
			cached[dir] = who.Holder
		}
		if err := tokens.Put(ctx, pairCodeTenant(), m, &TokenRef{ID: m, Subject: who.Holder}); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `INSERT INTO dblib_documents (collection, workspace, id, subject, account, doc)
			VALUES ($1,'system',$2,'system','system',$3)`, collPairCodes, m, `{"Subject":"`+who.Holder+`"}`)
		return err
	}
	purgetest.Run(t, purgetest.Config{DB: db, Spec: *spec, Write: write})

	for dir, holder := range cached {
		_, err := os.Stat(dir)
		// purgetest deletes the first person it writes and keeps the second.
		t.Logf("%s: there %v", holder, err == nil)
	}
	gone, kept := 0, 0
	for dir := range cached {
		if _, err := os.Stat(dir); err == nil {
			kept++
		} else {
			gone++
		}
	}
	if gone == 0 || kept == 0 {
		t.Errorf("cached files: %d directories gone, %d left", gone, kept)
	}
	const deleted = "gone@example.test"
	if err := spec.Close(ctx, deleted, "run"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO dblib_documents (collection, workspace, id, subject, account)
		VALUES ('koreader_books','w','late',$1,$1)`, deleted); err == nil {
		t.Error("a book written for a deleted account")
	}
}
