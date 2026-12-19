// Command astroneerd is OpenPak's ASTRONEER edge service for the Switch build
// (0100E63013E60000, UE4 "Astro") when a console is redirected to OpenPak.
//
// The game talks to two backends (see docs/protocol.md):
//
//	NEX (PRUDP) — matchmaking, NAT traversal, ranking: served by
//	platforms/switch/games/switch-nex once the title is registered there
//	(see docs/nex-title-spec.md). This daemon carries no NEX transport;
//	it only reports the configured NEX station URL on /readyz.
//	PlayFab UE4 Client API (<TitleId>.playfabapi.com) — identity and
//	backend calls: served locally and TitleId-agnostically, since the
//	real TitleId is still inside the game's encrypted pak. Any Host
//	subdomain and any TitleId field are accepted; both are only logged
//	(the capture for TitleId recovery). Point ASTRONEER_PLAYFAB_URL at
//	the shared shim after the TitleId is recovered and the shim carries
//	this title's tenant.
//
// The contract was read out of the Switch executable; see docs/protocol.md.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// Config is every knob, each settable by flag or environment.
type Config struct {
	Addr       string // plain HTTP listen address (behind the TLS terminator)
	HealthAddr string // health listen address
	NexBase    string // switch-nex NEX port base for this title (auth=base, secure=base+1)
	NexHost    string // switch-nex host the console is told to dial
	PlayFabURL string // playfab shim base URL (empty = tenant not configured yet)
	TitleID    string // Switch title ID this service answers for
}

func main() {
	listeners := newHTTPGroup()
	defer listeners.stop()
	cfg := loadFlags()
	s := &server{cfg: cfg, playfab: newPlayFabStub(cfg)}

	{
		h := http.NewServeMux()
		h.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
		log.Printf("[astroneer] health on %s", cfg.HealthAddr)
		listeners.listen(&http.Server{Addr: cfg.HealthAddr, Handler: h})
	}

	log.Printf("[astroneer] serving HTTP on %s (title %s, nex %s:%s)", cfg.Addr, cfg.TitleID, cfg.NexHost, cfg.NexBase)
	listeners.listen(&http.Server{Addr: cfg.Addr, Handler: s.handler()})
	listeners.wait()
}

type server struct {
	cfg     *Config
	playfab *playfabStub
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

// readyz reports whether the game's two middleware backends are configured.
// NEX is ready when switch-nex serves this title's port base; PlayFab is
// served locally and TitleId-agnostically unless ASTRONEER_PLAYFAB_URL
// points at the shared shim (post-TitleId-recovery).
func (s *server) readyz(w http.ResponseWriter, _ *http.Request) {
	nex := "unregistered"
	if s.cfg.NexHost != "" && s.cfg.NexBase != "" {
		nex = fmt.Sprintf("switch-nex %s:%s (auth=base secure=base+1)", s.cfg.NexHost, s.cfg.NexBase)
	}
	pf := "local titleid-agnostic"
	if s.playfab.url != "" {
		pf = "proxy " + s.playfab.url
	}
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, "title=%s\nnex=%s\nplayfab=%s\n", s.cfg.TitleID, nex, pf)
}
