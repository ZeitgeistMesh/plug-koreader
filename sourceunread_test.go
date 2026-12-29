package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xf/controller/pkg/dblib"
)

// unreadDoc is a store whose Get fails while down.
type unreadDoc[T any] struct {
	dblib.DocStore[T]
	down bool
}

func (s *unreadDoc[T]) Get(ctx context.Context, tk dblib.TenantKey, id string) (*T, error) {
	if s.down {
		return nil, errors.New("dial tcp: connection refused")
	}
	return s.DocStore.Get(ctx, tk, id)
}

// A saved source or book list that cannot be read is not written over and not deleted: a blank password means "keep the saved
// one", and only the list's own document names the slices it is stored in.
func TestASourceThatCannotBeReadIsLeftAsItIs(t *testing.T) {
	a := testApp()
	ctx := context.Background()
	me := "m@zm.is"
	tk := tenant(me)
	sources, catalogs := &unreadDoc[Source]{DocStore: a.sources}, &unreadDoc[Catalog]{DocStore: a.catalogs}
	a.sources, a.catalogs = sources, catalogs
	keep := map[string]any{"url": "https://books.zm.is", "username": "mark"}
	if res := a.handleSourceSet(ctx, me, tk, map[string]any{"url": "https://books.zm.is", "username": "mark", "password": "hunter2-secret"}); res["error"] != nil {
		t.Fatalf("set: %v", res)
	}
	list := &Catalog{ID: catalogID, SourceURL: "https://books.zm.is", RefreshedAt: nowRFC(), Entries: []CatalogEntry{{ID: "a", Title: "A"}}}
	if err := a.saveCatalog(ctx, tk, list); err != nil {
		t.Fatal(err)
	}
	whole := func(when string) {
		t.Helper()
		sources.down, catalogs.down = false, false
		if s := a.loadSource(ctx, tk); s == nil || s.Username != "mark" || a.secrets.Open(s.Secret) != "hunter2-secret" {
			t.Errorf("%s: the source is %+v, want it as saved with its password", when, s)
		}
		if c := a.loadCatalog(ctx, tk); c == nil || len(c.Entries) != 1 {
			t.Errorf("%s: the list is %+v, want its one book", when, c)
		}
	}
	refused := func(what string, res map[string]any) {
		t.Helper()
		if msg, _ := res["error"].(string); !strings.Contains(msg, "Could not read") {
			t.Errorf("%s = %v, want that the settings could not be read", what, res)
		}
	}
	sources.down = true
	refused("set", a.handleSourceSet(ctx, me, tk, keep))
	refused("test", a.handleSourceTest(ctx, me, tk, map[string]any{}))
	whole("source unread")
	catalogs.down = true
	refused("set with another name", a.handleSourceSet(ctx, me, tk, map[string]any{"url": "https://books.zm.is", "username": "mark2"}))
	whole("list unread")
	catalogs.down = true
	refused("delete", a.handleSourceDelete(ctx, me, tk, map[string]any{}))
	whole("list unread at delete")

	if res := a.handleSourceDelete(ctx, me, tk, map[string]any{}); res["error"] != nil || a.loadSource(ctx, tk) != nil {
		t.Errorf("delete once both can be read = %v", res)
	}
	if left, _ := a.chunks.List(ctx, tk); len(left) != 0 {
		t.Errorf("%d slices of the list left behind", len(left))
	}
}
