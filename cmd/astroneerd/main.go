// Command astroneerd is OpenPak's ASTRONEER edge service for the Switch build
// (0100E63013E60000, UE4 "Astro", PlayFab TitleId 5EA1) when a console is
// redirected to OpenPak.
//
// The game talks to two backends (see docs/protocol.md):
//
//	NEX (PRUDP) — matchmaking, NAT traversal, ranking: served by
//	platforms/switch/games/switch-nex on port base 23180.
//	PlayFab UE4 Client API (5EA1.playfabapi.com) — identity, EXO Outfitters
//	store, QBITS wallet (backed 1:1 by OpenPak Rewards points), customization
//	inventory, MOTD, and persisted UserData: served by this daemon.
package main

import (
	"crypto/subtle"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// Config is every knob, each settable by flag or environment.
type Config struct {
	Addr          string // plain HTTP listen address (behind the TLS terminator)
	HealthAddr    string // health listen address
	NexBase       string // switch-nex NEX port base for this title (auth=base, secure=base+1)
	NexHost       string // switch-nex host the console is told to dial
	PlayFabURL    string // playfab shim base URL (empty = serve PlayFab locally)
	TitleID       string // Switch title ID this service answers for
	NXInternalURL string // nx-baas internal API URL for NSA token verification
	NXInternalKey string // shared secret for nx-baas internal API
	RewardsURL       string // OpenPak Rewards base URL
	RewardsKey       string // OpenPak Rewards X-Internal-Key
	RewardsGame      string // OpenPak Rewards game slug ("astroneer")
	AchievementsAddr string // optional OpenPak achievements core gRPC address
	AchievementsKey  string // OpenPak achievements core internal key
	StateDir         string // optional state directory for persisted UserData
}

func main() {
	listeners := newHTTPGroup()
	defer listeners.stop()
	cfg := loadFlags()
	s := &server{cfg: cfg, playfab: newPlayFabStub(cfg)}

	{
		h := http.NewServeMux()
		h.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
		h.HandleFunc("DELETE /internal/accounts/{id}/data", s.eraseAccount)
		log.Printf("[astroneer] health on %s", cfg.HealthAddr)
		listeners.listen(&http.Server{Addr: cfg.HealthAddr, Handler: h})
	}

	log.Printf("[astroneer] serving HTTP on %s (title %s, nex %s:%s, catalog=%d, nx=%t, rewards=%t)",
		cfg.Addr, cfg.TitleID, cfg.NexHost, cfg.NexBase,
		len(s.playfab.catalog.items), s.playfab.nx != nil, s.playfab.rewards != nil)
	listeners.listen(&http.Server{Addr: cfg.Addr, Handler: s.handler()})
	listeners.wait()
}

type server struct {
	cfg     *Config
	playfab *playfabStub
}

func (s *server) eraseAccount(w http.ResponseWriter, r *http.Request) {
	if s.cfg.NXInternalKey != "" {
		got := r.Header.Get("X-Internal-Key")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.NXInternalKey)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "account id required", http.StatusBadRequest)
		return
	}
	removed := s.playfab.userData.eraseAccount(id)
	log.Printf("[astroneer] erased account data rows=%d", removed)
	w.WriteHeader(http.StatusNoContent)
}

// handler builds the main HTTP handler. UE4's PlayFabRuntimeSettings in
// ASTRONEER carries a trailing slash on ProductionEnvironmentURL
// ("https://5EA1.playfabapi.com/"), so the client sends double-slash paths
// like POST //Client/LoginWithNintendoServiceAccount. Collapsing repeated
// slashes before http.ServeMux prevents Go's automatic 307 redirect, which
// Switch libcurl does not follow on POST.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("/readyz", s.readyz)
	// The TLS terminator forwards the game's native PlayFab paths; the
	// /playfab/ prefix is this daemon's historic alias for the same API.
	mux.Handle("/playfab/", s.playfab)
	mux.Handle("/Client/", s.playfab)
	mux.Handle("/Authentication/", s.playfab)
	mux.Handle("/Event/", s.playfab)
	mux.Handle("/CloudScript/", s.playfab)
	mux.Handle("/Data/", s.playfab)
	mux.Handle("/File/", s.playfab)
	mux.Handle("/Profile/", s.playfab)
	mux.Handle("/Economy/", s.playfab)
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			// ASTRONEER probes GET https://5EA1.playfabapi.com/ on boot to test
			// PlayFab reachability; a 404 causes the game to stay offline and
			// skip PlayFab login, EXO Outfitters store, and events.
			log.Printf("[astroneer] probe %s host=%s path=/ -> 200", r.Method, playfabHostTag(r))
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, "ok\n")
			}
			return
		}
		log.Printf("[astroneer] unhandled %s host=%s path=%s -> 404", r.Method, playfabHostTag(r), r.URL.Path)
		http.NotFound(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "//") {
			r2 := r.Clone(r.Context())
			u := *r.URL
			for strings.Contains(u.Path, "//") {
				u.Path = strings.ReplaceAll(u.Path, "//", "/")
			}
			r2.URL = &u
			r = r2
		}
		mux.ServeHTTP(w, r)
	})
}

// readyz reports whether the game's middleware backends are configured.
func (s *server) readyz(w http.ResponseWriter, _ *http.Request) {
	nex := "unregistered"
	if s.cfg.NexHost != "" && s.cfg.NexBase != "" {
		nex = fmt.Sprintf("switch-nex %s:%s (auth=base secure=base+1)", s.cfg.NexHost, s.cfg.NexBase)
	}
	pf := fmt.Sprintf("local catalog=%d rewards=%t", len(s.playfab.catalog.items), s.playfab.rewards != nil)
	if s.playfab.url != "" {
		pf = "proxy " + s.playfab.url
	}
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, "title=%s\nnex=%s\nplayfab=%s\n", s.cfg.TitleID, nex, pf)
}
