// Command plug-reader — Your reading, measured — pages, sessions and highlights, straight from your e-reader.
package main

import (
	"database/sql"
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"xf/controller/pkg/dblib"
	"xf/controller/pkg/demo"
	"xf/controller/pkg/flowweb"
	"xf/controller/pkg/iam"
	"xf/controller/pkg/plugauth"
	"xf/controller/pkg/plugcfg"
	"xf/controller/pkg/plugrun"
	"xf/controller/pkg/resource"
	"xf/controller/pkg/secretbox"
	"xf/controller/pkg/userpurge"
	"xf/controller/pkg/xats"
)

type app struct {
	db        *sql.DB
	items     dblib.DocStore[Book]
	closed *userpurge.ClosedTable // who is being deleted (account.go); nil when deletion is off
	item      *resource.Resource[Book]
	// test seam for emitReadingChanged (readingchanged.go)
	readingSaid func(subject, workspace string)
	rt        *plugrun.Runtime
	publicURL string
	webGroup  string
	// attempt limits for /api/pair (pairweb.go)
	pairLimitOnce       sync.Once
	pairByAddr, pairAll *flowweb.RateLimiter

	// The reading rail: paired devices, the codes that create them, and the RAW
	// events a device sends. Raw on purpose — see ingest.go.
	devices   dblib.DocStore[Device]
	pairCodes dblib.DocStore[PairCode]
	events    dblib.DocStore[ReadEvent]
	tokens    dblib.DocStore[TokenRef]
	cards     dblib.DocStore[Card]

	// The book server a person connects (source.go), the saved copy of its catalog and the
	// temporary cache of files fetched from it (catalog.go).
	sources    dblib.DocStore[Source]
	catalogs   dblib.DocStore[Catalog]
	chunks     dblib.DocStore[CatalogChunk] // the list itself, in slices (catalog.go)
	catMem     catCache
	progress   dblib.DocStore[Progress] // where a person is in each book (progress.go)
	secrets    secretbox.Guard
	files      *fileCache
	refreshMu  sync.Mutex
	refreshing map[string]bool
	iam        roleHolder
	clientFn   func(*Source) (*opdsClient, error) // tests only

	// Derived state. index caches the aggregate over events (summary.go); tz caches the
	// caller→timezone resolve. Both are rebuilt rather than persisted — they are a view
	// of the raw rows, and a view that can go stale silently is worse than one that is
	// recomputed when the only writer runs.
	index *indexCache
	// demoSeeded remembers the demo workspaces already seeded by this process (demo.go).
	demoSeeded sync.Map

	// Stars and tags are vision's; this is the cache of vision's answer and the way to
	// ask it (annotate.go).
	vision  visionPeer
	// morning is each person's choices for the e-reader's morning procedure (morning.go).
	morning dblib.DocStore[MorningSettings]
	ann     *annCache
	annOnce sync.Once

	// generated is the scaffolded Book CRUD surface, which used to be mounted at "/".
	// serveReadingRoot falls through to it for any path the hand-written pages do not
	// claim. nil before the Web hook runs, which is why serveReadingRoot checks.
	generated http.Handler
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	base := plugcfg.LoadBase("PLUG_READER_")
	// Declared HERE, never derived in a library: xfctl finds a plug's JID by
	// regex-scanning THIS repository for exactly this idiom. A JID that lives only in a
	// shared package is invisible to it — the plug then gets an EMPTY systemd env file,
	// no NATS configuration and no XMPP component, and nothing says so.
	base.ComponentJID = plugcfg.Env("PLUG_READER_COMPONENT_JID", plugcfg.Svc("reader"))
	base.ComponentName = plugcfg.Env("PLUG_READER_COMPONENT_NAME", "plug-reader")
	base.WebGroup = plugcfg.Env("PLUG_READER_WEB_GROUP", "plug_reader")
	base.SocketPath = plugcfg.Env("PLUG_READER_SOCKET_PATH",
		plugcfg.RunDir()+"/reader.sock")

	pg, err := dblib.OpenPostgres(ctx, dblib.PostgresOptions{
		DSN: plugcfg.Env("PLUG_READER_POSTGRES_DSN", "postgresql:///koreader?host=/run/postgresql&sslmode=disable"),
	})
	if err != nil {
		log.Fatalf("plug-reader: postgres: %v", err)
	}
	defer pg.Close()

	items, err := dblib.NewPostgresDocStore[Book](ctx, pg, collBooks)
	if err != nil {
		log.Fatalf("plug-reader: store: %v", err)
	}

	devices, err := dblib.NewPostgresDocStore[Device](ctx, pg, collDevices)
	if err != nil {
		log.Fatalf("plug-reader: device store: %v", err)
	}
	pairCodes, err := dblib.NewPostgresDocStore[PairCode](ctx, pg, collPairCodes)
	if err != nil {
		log.Fatalf("plug-reader: pair-code store: %v", err)
	}
	events, err := dblib.NewPostgresDocStore[ReadEvent](ctx, pg, collEvents)
	if err != nil {
		log.Fatalf("plug-reader: event store: %v", err)
	}
	tokens, err := dblib.NewPostgresDocStore[TokenRef](ctx, pg, collTokens)
	if err != nil {
		log.Fatalf("plug-reader: token store: %v", err)
	}
	cards, err := dblib.NewPostgresDocStore[Card](ctx, pg, collCards)
	if err != nil {
		log.Fatalf("plug-reader: card store: %v", err)
	}
	sources, err := dblib.NewPostgresDocStore[Source](ctx, pg, collSource)
	if err != nil {
		log.Fatalf("plug-reader: source store: %v", err)
	}
	catalogs, err := dblib.NewPostgresDocStore[Catalog](ctx, pg, collCatalog)
	if err != nil {
		log.Fatalf("plug-reader: catalog store: %v", err)
	}

	chunks, err := dblib.NewPostgresDocStore[CatalogChunk](ctx, pg, collCatalogChunk)
	if err != nil {
		log.Fatalf("plug-reader: catalog chunk store: %v", err)
	}

	progress, err := dblib.NewPostgresDocStore[Progress](ctx, pg, collProgress)
	if err != nil {
		log.Fatalf("plug-reader: progress store: %v", err)
	}

	morning, err := dblib.NewPostgresDocStore[MorningSettings](ctx, pg, collMorning)
	if err != nil {
		log.Fatalf("plug-reader: morning store: %v", err)
	}

	a := &app{db: pg.DB(), morning: morning, items: items, webGroup: base.WebGroup,
		devices: devices, pairCodes: pairCodes, events: events, tokens: tokens, cards: cards,
		index: newIndexCache(), sources: sources, catalogs: catalogs, chunks: chunks, progress: progress,
		secrets: secretbox.GuardFromEnv("PLUG_READER_"), refreshing: map[string]bool{},
		files: newFileCache(plugcfg.Env("PLUG_READER_CACHE_DIR", filepath.Join(os.TempDir(), "plug-reader-books")),
			int64(plugcfg.EnvInt("PLUG_READER_CACHE_MAX_MB", 1024))<<20, 24*time.Hour, int64(plugcfg.EnvInt("PLUG_READER_CACHE_MAX_FILE_MB", 200))<<20),
		publicURL: plugcfg.Env("PLUG_READER_PUBLIC_URL", plugcfg.SvcURL("reader"))}
	a.item = a.itemEntity()

	// Account deletion is set up before anything is answered.
	purge, perr := a.openDeletion(ctx)
	if perr != nil {
		log.Printf("plug-reader: account deletion is off: %v", perr)
		purge = nil
	}

	rt, err := plugrun.Run(ctx, plugrun.Spec{
		UserPurge: purge,
		// The component is registered with prosody, and plugrun opens the link from
		// exactly these two. Leave them out and the component NEVER CONNECTS while
		// nothing on this side says so — only prosody complains, bouncing a delivery
		// error back to whoever messaged the plug. Four plugs lost XMPP for two days
		// this way and the symptom was a red (!) on a phone.
		XMPPAddress:    plugcfg.Env("PLUG_READER_XMPP_ADDRESS", ""),
		XMPPSecretFile: plugcfg.Env("PLUG_READER_XMPP_SECRET_FILE", ""),

		Base:     base,
		Manifest: a.manifest(base),
		Dispatch: a.dispatch,
		Web: func(rt *plugrun.Runtime) http.Handler {
			mux := http.NewServeMux()
			mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })

			// THE DEVICE ENDPOINTS COME FIRST and are deliberately outside the web
			// gate: a reader holds a bearer token, not an SSO session, and the edge
			// routes a Bearer request straight to this socket with identity headers
			// stripped. Both handlers authenticate on the token alone and read no
			// Remote-* header, so a forged one is inert.
			mux.HandleFunc("/api/pair", a.serveAPIPair)
			mux.HandleFunc("/api/ingest", a.serveIngest)
			// Vision's review deck on the reader (visioncards.go): the same token, no session.
			mux.HandleFunc("/api/vision/tree", a.serveVisionTree)
			mux.HandleFunc("/api/vision/due", a.serveVisionDue)
			mux.HandleFunc("/api/vision/cards", a.serveVisionCards)
			mux.HandleFunc("/api/vision/grade", a.serveVisionGrade)
			mux.HandleFunc("/api/morning", a.serveMorningPacket)
			mux.HandleFunc("/api/addon", a.serveAddonPackage)

			// The human half, behind the ordinary gate.
			mux.HandleFunc("/", a.serveReadingRoot)
			mux.HandleFunc("/day", a.serveDay)
			mux.HandleFunc("/calendar", a.serveCalendar)
			mux.HandleFunc("/year", a.serveYear)
			mux.HandleFunc("/year.png", a.serveYearImage)
			mux.HandleFunc("/stats", a.serveStats)
			mux.HandleFunc("/stats.png", a.serveStatsImage)
			// /quotes, /quote and the browser's action route: the shared quote
			// browser (quotebrowse.go), mounted rather than written here.
			a.quoteView().Mount(mux, a.webGate, a.page)
			// /books is the saved list of the person's book server; what they have read, by
			// book, is /reading.
			mux.HandleFunc(booksPath, a.serveLibrary)
			mux.HandleFunc(booksPath+"/file", a.serveBookFile)
			mux.HandleFunc(pdfJSPath, servePDFJS)
			mux.HandleFunc(booksPath+"/cover", a.serveBookCover)
			mux.HandleFunc(booksPath+"/read", a.serveBookRead)
			mux.HandleFunc(booksPath+"/read/res", a.serveBookRes)
			mux.HandleFunc(booksPath+"/read/progress", a.serveReadProgress)
			mux.HandleFunc(booksPath+"/read/highlight", a.serveReadHighlight)
			mux.HandleFunc(settingsPath, a.serveSettings)
			mux.HandleFunc(readingPath, serveReadingMoved)
			mux.HandleFunc(readingPath+".json", a.serveBooksExport)
			// Review moved to vision (design §1.4): the same session, starred memories only.
			mux.HandleFunc("/review", a.serveReviewMoved)
			mux.HandleFunc("/tag", a.serveTag)
			mux.HandleFunc("/pair", a.servePair)
			mux.HandleFunc("/pair/delete", a.servePairDelete)
			mux.HandleFunc("/addon", a.serveAddon)
			mux.HandleFunc("/addon/"+addonDirName+".zip", a.serveAddonZip)
			mux.HandleFunc("/addon/file/", a.serveAddonFile)

			// The generated CRUD surface: the list, the separate /book/new create
			// page, add, delete, the step wizard and the window-manager entity. There
			// is no HTML in this repository, which is why there is nothing here to
			// style, boost or gate a second time.
			//
			// It can no longer own "/" — the calendar does, because the reading is what
			// this product is for and it was reachable from nowhere. ServeMux panics on
			// a second registration of the same pattern, so the generated surface is
			// held here and serveReadingRoot delegates every path except "/" to it,
			// which keeps /book/new and the rest exactly where they were.
			a.generated = a.item.Handler(rt.WebAuthz(), nav("/"))
			return mux
		},
		BillingJID: plugcfg.Env("PLUG_READER_BILLING_JID", plugcfg.Svc("billing")),
		LocalTrust: plugcfg.EnvBool("PLUG_READER_LOCAL_TRUST", true),
		// A demo subject resolves to its own ephemeral workspace on the web path AND
		// on cross-plug fan-out, so the demo runs the REAL code against isolated
		// storage rather than a mock of it.
		WorkspaceResolverWrap: demo.WorkspaceResolver,
		// vision's demo pulls its mirror of the demo visitor's highlights from here, as
		// that visitor; DemoReadable admits only a well-formed demo subject, whose
		// workspace is its own demo:<nonce> (memory demo-readable-vs-freeuiaffordance).
		DemoReadable: func(node string) bool { return node == capQuoteExport || node == capLifeGoalsList },
	})
	if err != nil {
		log.Fatalf("plug-reader: %v", err)
	}
	a.rt = rt
	a.iam = &iam.Client{Rt: rt, Target: plugcfg.Env("PLUG_READER_IAM_JID", plugcfg.Svc("iam"))}
	// Without a meshsec key every role check goes out unproven and is denied, which turns a
	// granted iam.tailnet.use into "no": the owner's own server would then be refused. The
	// deploy gate catches it; this is the loud log if it happens anyway.
	iam.WatchProvisioning(ctx, rt, base.ComponentJID, true)
	a.vision = rtVisionPeer{a}
	defer rt.Close()
	a.subscribeVisionChanged()

	go a.files.janitor(ctx)
	go demo.RunCleanup(ctx, pg.DB(), time.Hour, 7*24*time.Hour, log.Printf)
	<-ctx.Done()
}

// nav is the plug's header. Keep it short — the brand already links home, so an entry
// pointing at "/" would be a second route to the same page. There is no Review entry:
// the owner found it confusing, and the review itself lives in vision.
func nav(active string) []flowweb.NavLink {
	links := []flowweb.NavLink{
		// NO "Reading" ENTRY: it pointed at "/" (the reading calendar), the page the brand
		// already links to.
		{Label: "Books", URL: booksPath, Icon: "fa-solid fa-book"},
		{Label: "Quotes", URL: "/quotes", Icon: "fa-solid fa-quote-left"},
		{Label: "Devices", URL: "/pair", Icon: "fa-solid fa-tablet-screen-button"},
		{Label: "Plugin", URL: "/addon", Icon: "fa-solid fa-puzzle-piece"},
		{Label: ui.NavSettings, URL: settingsPath, Icon: "fa-solid fa-gear"},
	}
	for i := range links {
		links[i].Active = links[i].URL == active
	}
	return links
}

// webGate is this plug's SINGLE web admission, used by every surface. A demo visitor
// holds no plug_koreader group by definition, so they must be recognised BEFORE the
// group gate — and doing that in ONE place is the only shape that survives someone
// adding a route later.
func (a *app) webGate(w http.ResponseWriter, r *http.Request) (string, bool) {
	if flowweb.IsDemoRequest(r) {
		return plugauth.FullIdentity(r), true
	}
	return flowweb.AuthGate(w, r, a.webGroup)
}

func (a *app) manifest(base plugcfg.Base) xats.Manifest {
	return xats.Manifest{
		Name: base.ComponentName, Title: readerApp.Name, Subtitle: "Your reading, measured — pages, sessions and highlights, straight from your e-reader.",
		Emoji: readerApp.Emoji, Icon: readerApp.Icon, IconColor: readerApp.IconColor,
		URL: a.publicURL, JID: base.ComponentJID, Version: base.ComponentVersion,
		Demo:     true,
		Overview: "Your reading, measured — pages, sessions and highlights, straight from your e-reader.",
		// Every capability comes from the one resource.Spec, which stamps a Command
		// and the required scopes on each. That is what mesh.verify checks, and
		// verify_contract_test.go asserts it here so a drift is a failing test rather
		// than a failed release.
		Capabilities: append(append(append(append(append(a.item.Capabilities(), morningCapabilities()...), sourceCapabilities()...), catalogCapabilities()...), progressCapabilities()...), pastListCapability(), readingSessionsCapability(), calendarCapability(), quoteListCapability(), quoteExportCapability(), cardsExportCapability(), lifeGoalsCapability()), // pastlist.go, quotelist.go, quoteexport.go
		Entities:     []xats.EntityDecl{a.item.EntityDecl()},
	}
}

func (a *app) dispatch(ctx context.Context, node string, meta map[string]any) map[string]any {
	tk := tenant(strings.TrimSpace(plugrun.Str(meta, "caller_user_id")))
	if a.item.Handles(node) {
		return a.item.Dispatch(ctx, node, tk, meta)
	}
	caller := strings.TrimSpace(plugrun.Str(meta, "caller_user_id"))
	switch node {
	case capSourceGet:
		return a.handleSourceGet(ctx, caller, tk, meta)
	case capSourceSet:
		return a.handleSourceSet(ctx, caller, tk, meta)
	case capSourceTest:
		return a.handleSourceTest(ctx, caller, tk, meta)
	case capSourceDelete:
		return a.handleSourceDelete(ctx, caller, tk, meta)
	case capCatalogList:
		return a.handleCatalogList(ctx, caller, tk, meta)
	case capCatalogRefresh:
		return a.handleCatalogRefresh(ctx, caller, tk, meta)
	case capProgressGet:
		return a.handleProgressGet(ctx, caller, tk, meta)
	case capProgressSet:
		return a.handleProgressSet(ctx, caller, tk, meta)
	case capHighlightAdd:
		return a.handleHighlightAdd(ctx, caller, tk, meta)
	case capMorningPacket, capMorningSettingsGet, capMorningSettingsSet:
		return a.dispatchMorning(ctx, node, caller, tk, meta)
	}
	if node == capCalendarGet {
		return a.handleCalendarGet(ctx, caller, tk, meta)
	}
	if node == capReadingSessions {
		return a.handleReadingSessions(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")), tk, meta)
	}
	if node == capPastList {
		return a.handlePastList(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")), tk, meta)
	}
	if node == capQuoteList {
		return a.handleQuoteList(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")), meta)
	}
	if node == capLifeGoalsList {
		return a.handleLifeGoals(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")))
	}
	if node == capCardsExport {
		return a.handleCardsExport(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")))
	}
	if node == capQuoteExport {
		return a.handleQuoteExport(ctx, strings.TrimSpace(plugrun.Str(meta, "caller_user_id")), meta)
	}
	// A TYPED rejection, not silence. mesh.verify probes every capability with an
	// empty payload and treats a typed refusal as proof the path is wired; an
	// "unknown capability" reply is how it detects one that is not.
	msg := "unknown capability: " + node
	return map[string]any{"error": msg, "body": msg}
}

