package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PlayFab UE4 Client API for ASTRONEER (5EA1.playfabapi.com).
//
// When NX_INTERNAL_URL + NX_INTERNAL_KEY are configured, Nintendo Service
// Account IdentityTokens are verified by openpak-nx-baas so each player maps
// to their stable OpenPak account & BAAS user ID. When REWARDS_EVENTS_URL +
// REWARDS_EVENTS_KEY are configured, the player's QBITS ("QB") balance,
// EXO Outfitters store offers, cosmetic inventory, and purchases are backed
// 1:1 by OpenPak Rewards.
//
// When ASTRONEER_PLAYFAB_URL is set, requests are reverse-proxied there instead.

const playfabMaxBody = 256 << 10

type playfabStub struct {
	titleID  string
	url      string // proxy target; empty = answer locally
	proxy    *httputil.ReverseProxy
	target   *url.URL
	key      []byte // per-boot HMAC key for local tokens
	now      func() time.Time
	nx           *nxIdentityClient
	rewards      *rewardsClient
	achievements achievementsSink
	catalog      *astroCatalog
	userData     *userDataStore
}

func newPlayFabStub(cfg *Config) *playfabStub {
	s := &playfabStub{
		titleID:      cfg.TitleID,
		now:          time.Now,
		nx:           newNXIdentityClient(cfg.NXInternalURL, cfg.NXInternalKey),
		rewards:      newRewardsClient(cfg.RewardsURL, cfg.RewardsKey, cfg.RewardsGame),
		achievements: newAchievementsClient(cfg.AchievementsAddr, cfg.AchievementsKey),
		catalog:      loadAstroCatalog(),
		userData:     newUserDataStore(cfg.StateDir),
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		log.Printf("[astroneer] !! no entropy for playfab tokens: %v", err)
	}
	s.key = key
	if cfg.PlayFabURL == "" {
		return s
	}
	u, err := url.Parse(cfg.PlayFabURL)
	if err != nil {
		log.Printf("[astroneer] !! bad playfab url %q: %v (answering locally)", cfg.PlayFabURL, err)
		s.url = ""
		return s
	}
	s.url = cfg.PlayFabURL
	s.target = u
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.URL.Path = "/Client" + r.In.URL.Path[len("/playfab"):]
			r.Out.URL.RawQuery = r.In.URL.RawQuery
		},
	}
	return s
}

func (s *playfabStub) local() bool { return s.proxy == nil }

func (s *playfabStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.local() {
		log.Printf("[astroneer] playfab -> %s%s", s.target.Host, r.URL.Path)
		s.proxy.ServeHTTP(w, r)
		return
	}
	s.serveLocal(w, r)
}

func (s *playfabStub) serveLocal(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, "/playfab"); ok {
		path = rest
		if !strings.HasPrefix(path, "/Client/") && !strings.HasPrefix(path, "/Authentication/") {
			path = "/Client" + rest
		}
	}
	rec := &playfabStatus{ResponseWriter: w, code: 200}
	defer func() {
		log.Printf("[astroneer] playfab host=%s operation=%s -> %d", playfabHostTag(r), r.URL.Path, rec.code)
	}()
	if r.Method != http.MethodPost {
		rec.Header().Set("Allow", "POST")
		playfabFailure(rec, 405, "InvalidParams", 1000, "Use POST.")
		return
	}
	if _, _, ok := splitPlayFab(path); !ok {
		playfabFailure(rec, 400, "InvalidParams", 1000, "Expected /Client/<Operation> or /Authentication/<Operation>.")
		return
	}
	switch path {
	case "/Client/LoginWithNintendoServiceAccount":
		s.login(rec, r, "service-account")
	case "/Client/LoginWithNintendoSwitchDeviceId":
		s.login(rec, r, "switch-device")
	case "/Client/LoginWithCustomID":
		s.login(rec, r, "custom")
	case "/Client/GetPlayFabIDsFromNintendoSwitchDeviceIds":
		s.getIDsFromSwitchDevices(rec, r)
	case "/Client/GetPhotonAuthenticationToken":
		s.photonToken(rec, r)
	case "/Client/GetTitleData":
		s.getTitleData(rec, r)
	case "/Client/GetTitleNews":
		s.getTitleNews(rec, r)
	case "/Client/GetUserData":
		s.getUserData(rec, r)
	case "/Client/GetUserReadOnlyData":
		s.getUserReadOnlyData(rec, r)
	case "/Client/UpdateUserData":
		s.updateUserData(rec, r)
	case "/Client/UpdateUserTitleDisplayName":
		s.updateUserTitleDisplayName(rec, r)
	case "/Client/GetPlayerSegments":
		s.staticData(rec, r, map[string]any{"Segments": []any{}})
	case "/Client/GetUserInventory":
		s.getUserInventory(rec, r)
	case "/Client/GetCatalogItems":
		s.getCatalogItems(rec, r)
	case "/Client/GetStoreItems":
		s.getStoreItems(rec, r)
	case "/Client/PurchaseItem":
		s.purchaseItem(rec, r)
	case "/Client/RedeemCoupon":
		s.redeemCoupon(rec, r)
	case "/Client/ExecuteCloudScript":
		s.executeCloudScript(rec, r)
	case "/Client/GetPlayerCombinedInfo":
		s.combinedInfo(rec, r)
	case "/Client/GetAccountInfo":
		s.accountInfo(rec, r)
	case "/Authentication/GetEntityToken":
		s.entityToken(rec, r)
	case "/Event/WriteEvents", "/Event/WriteTelemetryEvents":
		s.writeEvents(rec, r)
	case "/Client/WritePlayerEvent", "/Client/WriteTitleEvent":
		s.writePlayerEvent(rec, r)
	default:
		var in map[string]any
		if !playfabDecode(rec, r, &in) {
			return
		}
		log.Printf("[astroneer] playfab unimplemented %s keys=%v (empty success)", path, sortedKeys(in))
		playfabSuccess(rec, map[string]any{})
	}
}

func splitPlayFab(path string) (family, operation string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] != "" {
		return "", "", false
	}
	switch parts[1] {
	case "Client", "Authentication", "Event", "CloudScript", "Data", "File", "Profile", "Economy":
	default:
		return "", "", false
	}
	if parts[2] == "" || len(parts[2]) > 64 {
		return "", "", false
	}
	for _, c := range parts[2] {
		if c < 'A' || c > 'Z' {
			if c < 'a' || c > 'z' {
				return "", "", false
			}
		}
	}
	return parts[1], parts[2], true
}

func playfabHostTag(r *http.Request) string {
	host, _, _ := strings.Cut(r.Host, ":")
	host = strings.ToLower(host)
	sub, ok := strings.CutSuffix(host, ".playfabapi.com")
	if !ok || sub == "" || strings.Contains(sub, ".") {
		return "-"
	}
	return sub
}

type playfabStatus struct {
	http.ResponseWriter
	code int
}

func (w *playfabStatus) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }

func playfabWrite(w http.ResponseWriter, code int, data any) {
	body, err := json.Marshal(data)
	if err != nil {
		code = http.StatusInternalServerError
		body = []byte(`{"code":500,"status":"InternalServerError","error":"InternalServerError","errorCode":1110,"errorMessage":"Response encoding failed."}`)
	}
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func playfabSuccess(w http.ResponseWriter, data any) {
	playfabWrite(w, 200, map[string]any{"code": 200, "status": "OK", "data": data})
}

func playfabFailure(w http.ResponseWriter, status int, name string, code int, message string) {
	playfabWrite(w, status, map[string]any{"code": status, "status": http.StatusText(status), "error": name, "errorCode": code, "errorMessage": message})
}

func playfabDecode(w http.ResponseWriter, r *http.Request, out any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, playfabMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			playfabFailure(w, 413, "InvalidParams", 1000, "Request body too large.")
		} else {
			playfabFailure(w, 400, "InvalidParams", 1000, "Invalid request body.")
		}
		return false
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' || json.Unmarshal(b, out) != nil {
		playfabFailure(w, 400, "InvalidParams", 1000, "Expected one JSON object.")
		return false
	}
	return true
}

func playfabDecodeOptional(w http.ResponseWriter, r *http.Request, out any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, playfabMaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			playfabFailure(w, 413, "InvalidParams", 1000, "Request body too large.")
		} else {
			playfabFailure(w, 400, "InvalidParams", 1000, "Invalid request body.")
		}
		return false
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return true
	}
	if b[0] != '{' || json.Unmarshal(b, out) != nil {
		playfabFailure(w, 400, "InvalidParams", 1000, "Expected one JSON object.")
		return false
	}
	return true
}

type playfabEntityKey struct {
	ID   string `json:"Id"`
	Type string `json:"Type"`
}

type playfabEntityResult struct {
	Entity          playfabEntityKey `json:"Entity"`
	EntityToken     string           `json:"EntityToken"`
	TokenExpiration time.Time        `json:"TokenExpiration"`
}

type playfabInfoRequestParams struct {
	GetUserAccountInfo  bool     `json:"GetUserAccountInfo"`
	GetUserInventory    bool     `json:"GetUserInventory"`
	GetUserVirtualCurr  bool     `json:"GetUserVirtualCurrency"`
	GetUserData         bool     `json:"GetUserData"`
	UserDataKeys        []string `json:"UserDataKeys"`
	GetUserReadOnlyData bool     `json:"GetUserReadOnlyData"`
	GetTitleData        bool     `json:"GetTitleData"`
	TitleDataKeys       []string `json:"TitleDataKeys"`
	GetPlayerProfile    bool     `json:"GetPlayerProfile"`
	GetPlayerStatistics bool     `json:"GetPlayerStatistics"`
}

type playfabLoginResult struct {
	PlayFabID         string              `json:"PlayFabId"`
	SessionTicket     string              `json:"SessionTicket"`
	EntityToken       playfabEntityResult `json:"EntityToken"`
	NewlyCreated      bool                `json:"NewlyCreated"`
	LastLoginTime     time.Time           `json:"LastLoginTime"`
	SettingsForUser   map[string]bool     `json:"SettingsForUser"`
	InfoResultPayload map[string]any      `json:"InfoResultPayload,omitempty"`
}

func playfabID(kind, credential string) (playfabID, entityID string) {
	sum := sha256.Sum256([]byte("openpak/astroneer|" + kind + "|" + credential))
	hexsum := strings.ToUpper(hex.EncodeToString(sum[:]))
	return hexsum[:16], "E" + hexsum[16:48]
}

func (s *playfabStub) login(w http.ResponseWriter, r *http.Request, kind string) {
	var in struct {
		TitleID                string                    `json:"TitleId"`
		IdentityToken          string                    `json:"IdentityToken"`
		Token                  string                    `json:"Token"`
		NintendoSwitchDeviceId string                    `json:"NintendoSwitchDeviceId"`
		CustomID               string                    `json:"CustomId"`
		InfoRequestParameters  *playfabInfoRequestParams `json:"InfoRequestParameters"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	var credential string
	switch kind {
	case "service-account":
		credential = in.IdentityToken
		if credential == "" {
			credential = in.Token
		}
	case "switch-device":
		credential = in.NintendoSwitchDeviceId
	case "custom":
		credential = in.CustomID
	}
	if credential == "" || len(credential) > 8192 {
		playfabFailure(w, 400, "InvalidParams", 1000, "A login credential is required.")
		return
	}

	var (
		pid        string
		eid        string
		accountID  string
		baasUserID string
		nickname   string
	)

	if kind == "service-account" && s.nx != nil {
		id, err := s.nx.verifyIDToken(r.Context(), credential)
		if err != nil {
			switch {
			case errors.Is(err, errIdentityLocked):
				playfabFailure(w, 403, "AccountBanned", 1002, "Account is locked.")
			case errors.Is(err, errIdentityRejected):
				playfabFailure(w, 401, "NotAuthenticated", 1074, "Identity was rejected.")
			default:
				playfabFailure(w, 503, "ServiceUnavailable", 1123, "Identity service unavailable.")
			}
			return
		}
		if s.titleID != "" && id.ApplicationID != "" && !strings.EqualFold(id.ApplicationID, s.titleID) {
			playfabFailure(w, 400, "InvalidTitleId", 1004, "Nintendo token is not scoped to this title.")
			return
		}
		pid, eid = playfabID("baas", id.BaasUserID)
		accountID = id.AccountID
		baasUserID = id.BaasUserID
		nickname = id.Nickname
		if nickname != "" && s.userData.getDisplayName(pid) == "" {
			s.userData.setDisplayName(pid, accountID, nickname)
		}
	} else {
		pid, eid = playfabID(kind, credential)
	}

	now := s.now().UTC().Truncate(time.Second)
	cred := playfabCredential{
		Subject:    pid,
		Entity:     eid,
		AccountID:  accountID,
		BaasUserID: baasUserID,
	}
	session, _, _ := s.issue(cred, "session", now)
	entity, expiry, _ := s.issue(cred, "entity", now)
	res := playfabLoginResult{
		PlayFabID:     pid,
		SessionTicket: session,
		EntityToken: playfabEntityResult{
			Entity:          playfabEntityKey{ID: eid, Type: "title_player_account"},
			EntityToken:     entity,
			TokenExpiration: expiry,
		},
		NewlyCreated:  false,
		LastLoginTime: now,
		SettingsForUser: map[string]bool{
			"GatherDeviceInfo": false,
			"GatherFocusInfo":  false,
			"NeedsAttribution": false,
		},
	}
	if in.InfoRequestParameters != nil {
		res.InfoResultPayload = s.buildCombinedInfoPayload(r.Context(), cred, in.InfoRequestParameters)
	}
	playfabSuccess(w, res)
}

func (s *playfabStub) getTitleData(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Keys []string `json:"Keys"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	all := astroTitleDataMap()
	if len(in.Keys) == 0 {
		playfabSuccess(w, map[string]any{"Data": all})
		return
	}
	filtered := make(map[string]string, len(in.Keys))
	for _, k := range in.Keys {
		if v, ok := all[k]; ok {
			filtered[k] = v
		}
	}
	playfabSuccess(w, map[string]any{"Data": filtered})
}

func (s *playfabStub) getTitleNews(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Count int `json:"Count"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	news := astroTitleNews()
	if in.Count > 0 && in.Count < len(news) {
		news = news[:in.Count]
	}
	playfabSuccess(w, map[string]any{"News": news})
}

func (s *playfabStub) getUserData(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlayFabID string   `json:"PlayFabId"`
		Keys      []string `json:"Keys"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	pid := in.PlayFabID
	if c, ok := s.credentialFromTicket(r); ok {
		pid = c.Subject
	}
	if pid == "" {
		pid, _ = playfabID("custom", "anonymous")
	}
	data, ver := s.userData.get(pid, in.Keys)
	playfabSuccess(w, map[string]any{
		"Data":        data,
		"DataVersion": ver,
	})
}

func (s *playfabStub) getUserReadOnlyData(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	playfabSuccess(w, map[string]any{
		"Data":        map[string]any{},
		"DataVersion": 0,
	})
}

func (s *playfabStub) updateUserData(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Data         map[string]*string `json:"Data"`
		KeysToRemove []string           `json:"KeysToRemove"`
		Permission   string             `json:"Permission"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	cred, ok := s.credentialFromTicket(r)
	if !ok {
		pid, _ := playfabID("custom", "anonymous")
		cred.Subject = pid
	}
	ver := s.userData.update(cred.Subject, cred.AccountID, in.Data, in.KeysToRemove, in.Permission, s.now())
	playfabSuccess(w, map[string]any{"DataVersion": ver})
}

func (s *playfabStub) updateUserTitleDisplayName(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DisplayName string `json:"DisplayName"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.DisplayName)
	if cred, ok := s.credentialFromTicket(r); ok && name != "" {
		s.userData.setDisplayName(cred.Subject, cred.AccountID, name)
	}
	playfabSuccess(w, map[string]any{"DisplayName": name})
}

func (s *playfabStub) fetchPlayerInventory(ctx context.Context, cred playfabCredential) (instances []map[string]any, balance int64, ok bool) {
	if s.rewards == nil || cred.BaasUserID == "" {
		// Standalone/test fallback: grant base items with 0 QB.
		baseRefs := make([]string, 0, 40)
		for i := range s.catalog.items {
			if s.catalog.items[i].Origin == "base" {
				baseRefs = append(baseRefs, s.catalog.items[i].ItemID)
			}
		}
		return s.catalog.buildInventoryInstances(baseRefs), 0, true
	}
	rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	inv, err := s.rewards.inventory(rctx, cred.BaasUserID)
	if err != nil {
		log.Printf("[astroneer] rewards inventory error: %v", err)
		return nil, 0, false
	}
	refs := make([]string, 0, len(inv.Base)+len(inv.Owned))
	for _, b := range inv.Base {
		refs = append(refs, b.GameRef)
	}
	var bal int64
	if inv.Account != "" && !inv.Frozen {
		bal = inv.Balance
		if bal > math.MaxInt32 {
			bal = math.MaxInt32
		}
		for _, o := range inv.Owned {
			refs = append(refs, o.GameRef)
		}
	}
	return s.catalog.buildInventoryInstances(refs), bal, true
}

func (s *playfabStub) getUserInventory(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	cred, ok := s.credentialFromTicket(r)
	if !ok {
		if s.nx != nil {
			playfabFailure(w, 401, "NotAuthenticated", 1074, "Valid session ticket required.")
			return
		}
		cred.Subject, _ = playfabID("custom", "anonymous")
	}
	instances, bal, ok := s.fetchPlayerInventory(r.Context(), cred)
	if !ok {
		playfabFailure(w, 503, "ServiceUnavailable", 1123, "Rewards inventory unavailable.")
		return
	}
	playfabSuccess(w, map[string]any{
		"PlayFabId":                    cred.Subject,
		"Inventory":                    instances,
		"VirtualCurrency":              map[string]int64{astroCurrency: bal},
		"VirtualCurrencyRechargeTimes": map[string]any{},
	})
}

func (s *playfabStub) getCatalogItems(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CatalogVersion string `json:"CatalogVersion"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	catVer := strings.TrimSpace(in.CatalogVersion)
	if catVer == "" {
		catVer = astroCatalogVer
	}
	var livePrices map[string]int
	if s.rewards != nil {
		if cred, ok := s.credentialFromTicket(r); ok && cred.BaasUserID != "" {
			rctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			defer cancel()
			if shop, err := s.rewards.shop(rctx, cred.BaasUserID); err == nil {
				livePrices = make(map[string]int, len(shop.Items))
				for _, it := range shop.Items {
					livePrices[it.GameRef] = it.Price
				}
			} else {
				log.Printf("[astroneer] rewards shop lookup for catalog failed: %v", err)
			}
		}
	}
	playfabSuccess(w, map[string]any{
		"Catalog": s.catalog.buildPlayFabCatalog(catVer, livePrices),
	})
}

func (s *playfabStub) getStoreItems(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CatalogVersion string `json:"CatalogVersion"`
		StoreID        string `json:"StoreId"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	catVer := strings.TrimSpace(in.CatalogVersion)
	if catVer == "" {
		catVer = astroCatalogVer
	}
	storeID := strings.TrimSpace(in.StoreID)
	log.Printf("[astroneer] playfab GetStoreItems storeId=%q catalog=%q", storeID, catVer)

	// OpenPak never sells real-money QBITS packs; Rewards points ARE QBITS.
	if strings.Contains(strings.ToLower(storeID), "currency") {
		playfabSuccess(w, map[string]any{
			"StoreId":        storeID,
			"CatalogVersion": catVer,
			"Store":          []any{},
			"MarketingData":  map[string]any{"DisplayName": "OpenPak Rewards"},
		})
		return
	}

	var offers []rewardsShopItem
	if s.rewards != nil {
		cred, ok := s.credentialFromTicket(r)
		if ok && cred.BaasUserID != "" {
			rctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			defer cancel()
			shop, err := s.rewards.shop(rctx, cred.BaasUserID)
			if err != nil {
				log.Printf("[astroneer] rewards shop error: %v", err)
				playfabFailure(w, 503, "ServiceUnavailable", 1123, "Rewards shop unavailable.")
				return
			}
			offers = shop.Items
		}
	}

	if storeID == "" {
		storeID = "SwitchItemStore"
	}
	playfabSuccess(w, map[string]any{
		"StoreId":        storeID,
		"CatalogVersion": catVer,
		"Store":          s.catalog.buildPlayFabStore(offers),
		"MarketingData":  map[string]any{"DisplayName": "EXO Outfitters"},
	})
}

func (s *playfabStub) purchaseItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ItemID          string `json:"ItemId"`
		VirtualCurrency string `json:"VirtualCurrency"`
		Price           *int   `json:"Price"`
		CatalogVersion  string `json:"CatalogVersion"`
		StoreID         string `json:"StoreId"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	itemID := strings.TrimSpace(in.ItemID)
	if itemID == "" || in.Price == nil || *in.Price < 0 || *in.Price > math.MaxInt32 {
		playfabFailure(w, 400, "InvalidParams", 1000, "ItemId and non-negative Price are required.")
		return
	}
	if strings.TrimSpace(in.VirtualCurrency) != astroCurrency {
		playfabFailure(w, 400, "InvalidVirtualCurrency", 1075, "Only QBITS (OpenPak Rewards points) are accepted.")
		return
	}
	catVer := strings.TrimSpace(in.CatalogVersion)
	if catVer == "" {
		catVer = astroCatalogVer
	}
	cred, ok := s.credentialFromTicket(r)
	if !ok || (s.rewards != nil && cred.BaasUserID == "") {
		playfabFailure(w, 401, "NotAuthenticated", 1074, "Valid session ticket required.")
		return
	}
	if s.rewards == nil {
		playfabFailure(w, 503, "ServiceUnavailable", 1123, "Rewards shop is not configured.")
		return
	}

	rctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	shop, err := s.rewards.shop(rctx, cred.BaasUserID)
	if err != nil {
		log.Printf("[astroneer] rewards shop lookup failed during purchase: %v", err)
		playfabFailure(w, 503, "ServiceUnavailable", 1123, "Rewards shop unavailable.")
		return
	}
	if shop.Account == "" {
		playfabFailure(w, 401, "NotAuthenticated", 1074, "No linked OpenPak Rewards account.")
		return
	}
	var (
		offer rewardsShopItem
		found bool
	)
	for _, it := range shop.Items {
		if it.GameRef == itemID {
			offer = it
			found = true
			break
		}
	}
	if !found {
		playfabFailure(w, 400, "ItemNotFound", 1042, "Item is not available in EXO Outfitters.")
		return
	}
	if offer.Owned {
		playfabSuccess(w, map[string]any{"Items": s.catalog.buildPurchaseInstances(itemID, catVer, 0)})
		return
	}
	if *in.Price != offer.Price {
		playfabFailure(w, 400, "WrongPrice", 1076, "Price does not match current OpenPak Rewards offer.")
		return
	}

	sum := sha256.Sum256([]byte(shop.Account + "\x00astroneer\x00" + itemID))
	transID := fmt.Sprintf("astro_%x", sum[:16])
	if err := s.rewards.redeem(rctx, cred.BaasUserID, itemID, transID, offer.Price); err != nil {
		var refusal *rewardsRefusal
		if errors.As(err, &refusal) {
			switch {
			case refusal.Code == "owned" || refusal.Code == "already_owned":
				playfabSuccess(w, map[string]any{"Items": s.catalog.buildPurchaseInstances(itemID, catVer, 0)})
			case refusal.Status == http.StatusPaymentRequired || refusal.Code == "insufficient" || refusal.Code == "insufficient_funds":
				playfabFailure(w, 400, "InsufficientFunds", 1059, "Not enough OpenPak Rewards points.")
			case refusal.Code == "price_mismatch" || refusal.Code == "price_changed":
				playfabFailure(w, 400, "WrongPrice", 1076, "Price does not match current offer.")
			case refusal.Status == http.StatusForbidden || refusal.Code == "frozen":
				playfabFailure(w, 403, "AccountBanned", 1002, "Rewards account is frozen.")
			case refusal.Status == http.StatusNotFound || refusal.Code == "not_found":
				playfabFailure(w, 400, "ItemNotFound", 1042, "Item is not available.")
			default:
				playfabFailure(w, 400, "InvalidParams", 1000, "Purchase could not be completed.")
			}
			return
		}
		log.Printf("[astroneer] rewards redeem error for %q: %v", itemID, err)
		playfabFailure(w, 503, "ServiceUnavailable", 1123, "Rewards purchase service unavailable.")
		return
	}

	log.Printf("[astroneer] purchased item=%s price=%d QB via OpenPak Rewards", itemID, offer.Price)
	playfabSuccess(w, map[string]any{
		"Items": s.catalog.buildPurchaseInstances(itemID, catVer, offer.Price),
	})
}

func (s *playfabStub) redeemCoupon(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CouponCode string `json:"CouponCode"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	playfabFailure(w, 400, "CouponDoesNotExist", 1190, "Coupons are not used on OpenPak; unlock cosmetics via OpenPak Rewards.")
}

func (s *playfabStub) writePlayerEvent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EventName string         `json:"EventName"`
		Body      map[string]any `json:"Body"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	if in.EventName != "" {
		log.Printf("[astroneer] playfab event=%q", in.EventName)
		low := strings.ToLower(in.EventName)
		if strings.Contains(low, "achievement") || strings.Contains(low, "trophy") {
			if cred, ok := s.credentialFromTicket(r); ok && cred.AccountID != "" {
				items := extractAstroneerAchievements(in.Body)
				if len(items) == 0 {
					items = []astroAchievement{{ID: in.EventName, Name: humanizeAchievementID(in.EventName)}}
				}
				s.recordAchievements(r.Context(), cred.AccountID, items)
			}
		}
	}
	playfabSuccess(w, map[string]any{"EventId": ""})
}

func (s *playfabStub) writeEvents(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Events []struct {
			Name    string         `json:"Name"`
			Payload map[string]any `json:"Payload"`
		} `json:"Events"`
	}
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	if len(in.Events) > 0 {
		cred, ok := s.verify(r.Header.Get("X-EntityToken"), "entity", s.now())
		if !ok {
			cred, ok = s.credentialFromTicket(r)
		}
		if ok && cred.AccountID != "" {
			var items []astroAchievement
			for _, ev := range in.Events {
				low := strings.ToLower(ev.Name)
				if strings.Contains(low, "achievement") || strings.Contains(low, "trophy") {
					extracted := extractAstroneerAchievements(ev.Payload)
					if len(extracted) == 0 && ev.Name != "" {
						extracted = []astroAchievement{{ID: ev.Name, Name: humanizeAchievementID(ev.Name)}}
					}
					items = append(items, extracted...)
				}
			}
			if len(items) > 0 {
				s.recordAchievements(r.Context(), cred.AccountID, items)
			}
		}
	}
	playfabSuccess(w, map[string]any{"AssignedEventIds": []string{}})
}

func (s *playfabStub) recordAchievements(ctx context.Context, accountID string, items []astroAchievement) {
	if s.achievements == nil || accountID == "" || len(items) == 0 {
		return
	}
	if err := s.achievements.Record(ctx, s.titleID, accountID, items, s.now()); err != nil {
		log.Printf("[astroneer] achievements record failed: %v", err)
	}
}

func (s *playfabStub) staticData(w http.ResponseWriter, r *http.Request, data map[string]any) {
	var in map[string]any
	if !playfabDecodeOptional(w, r, &in) {
		return
	}
	playfabSuccess(w, data)
}

func (s *playfabStub) executeCloudScript(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FunctionName      string         `json:"FunctionName"`
		FunctionParameter map[string]any `json:"FunctionParameter"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	result := map[string]any{}
	switch in.FunctionName {
	case "grantQbitsForDuplicateItems":
		result = map[string]any{
			"itemsRemoved": []any{},
			"qbitsGranted": 0,
		}
	case "markItemsSeen":
		result = map[string]any{"itemsMarkedSeen": []any{}}
	case "markItemsUnseen":
		result = map[string]any{"itemsRemoved": []any{}}
	case "grantAchievementRewards":
		result = map[string]any{}
		if cred, ok := s.credentialFromTicket(r); ok && cred.AccountID != "" {
			items := extractAstroneerAchievements(in.FunctionParameter)
			if len(items) > 0 {
				s.recordAchievements(r.Context(), cred.AccountID, items)
			} else if len(in.FunctionParameter) > 0 {
				log.Printf("[astroneer] grantAchievementRewards unrecognized param keys=%v", sortedKeys(in.FunctionParameter))
			}
		}
	case "runPostLoginHooks", "updateDlcTags", "validateOwnedEntitledDlcItems", "grantItems":
		result = map[string]any{}
	default:
		log.Printf("[astroneer] playfab CloudScript FunctionName=%q (empty success)", in.FunctionName)
	}
	playfabSuccess(w, map[string]any{
		"FunctionName":         in.FunctionName,
		"Revision":             1,
		"FunctionResult":       result,
		"Logs":                 []any{},
		"ExecutionTimeSeconds": 0.001,
		"ProcessorTimeSeconds": 0.001,
		"MemoryConsumedBytes":  0,
		"APIRequestsIssued":    0,
		"HttpRequestsIssued":   0,
	})
}

func sortedKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func (s *playfabStub) getIDsFromSwitchDevices(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TitleID                 string   `json:"TitleId"`
		NintendoSwitchDeviceIds []string `json:"NintendoSwitchDeviceIds"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	type mapping struct {
		NintendoSwitchDeviceId string `json:"NintendoSwitchDeviceId"`
		PlayFabID              string `json:"PlayFabId"`
	}
	out := make([]mapping, 0, len(in.NintendoSwitchDeviceIds))
	for _, id := range in.NintendoSwitchDeviceIds {
		if id == "" || len(id) > 256 || len(out) >= 100 {
			continue
		}
		pid, _ := playfabID("switch-device", id)
		out = append(out, mapping{id, pid})
	}
	playfabSuccess(w, map[string]any{"Data": out})
}

func (s *playfabStub) photonToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TitleID             string `json:"TitleId"`
		PhotonApplicationId string `json:"PhotonApplicationId"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	caller := sessionTicketHeader(r)
	if caller == "" {
		caller = "anonymous"
	}
	sum := sha256.Sum256([]byte("openpak/astroneer|photon|" + in.PhotonApplicationId + "|" + caller))
	playfabSuccess(w, map[string]any{
		"PhotonAuthenticationToken": "astro-" + base64.RawURLEncoding.EncodeToString(sum[:24]),
	})
}

func (s *playfabStub) buildCombinedInfoPayload(ctx context.Context, cred playfabCredential, params *playfabInfoRequestParams) map[string]any {
	payload := map[string]any{}
	wantAll := params == nil

	if wantAll || params.GetUserAccountInfo {
		acct := map[string]any{"PlayFabId": cred.Subject}
		if name := s.userData.getDisplayName(cred.Subject); name != "" {
			acct["TitleInfo"] = map[string]any{"DisplayName": name}
		}
		payload["AccountInfo"] = acct
	}
	if wantAll || params.GetUserInventory || params.GetUserVirtualCurr {
		instances, bal, ok := s.fetchPlayerInventory(ctx, cred)
		if ok {
			if wantAll || params.GetUserInventory {
				payload["UserInventory"] = instances
			}
			if wantAll || params.GetUserVirtualCurr {
				payload["UserVirtualCurrency"] = map[string]int64{astroCurrency: bal}
				payload["UserVirtualCurrencyRechargeTimes"] = map[string]any{}
			}
		}
	}
	if wantAll || params.GetUserData {
		var keys []string
		if params != nil {
			keys = params.UserDataKeys
		}
		data, ver := s.userData.get(cred.Subject, keys)
		payload["UserData"] = data
		payload["UserDataVersion"] = ver
	}
	if wantAll || params.GetUserReadOnlyData {
		payload["UserReadOnlyData"] = map[string]any{}
		payload["UserReadOnlyDataVersion"] = 0
	}
	if wantAll || params.GetTitleData {
		all := astroTitleDataMap()
		if params != nil && len(params.TitleDataKeys) > 0 {
			filtered := make(map[string]string, len(params.TitleDataKeys))
			for _, k := range params.TitleDataKeys {
				if v, exists := all[k]; exists {
					filtered[k] = v
				}
			}
			payload["TitleData"] = filtered
		} else {
			payload["TitleData"] = all
		}
	}
	if params != nil && params.GetPlayerStatistics {
		payload["PlayerStatistics"] = []any{}
	}
	if params != nil && params.GetPlayerProfile {
		prof := map[string]any{"PlayerId": cred.Subject}
		if name := s.userData.getDisplayName(cred.Subject); name != "" {
			prof["DisplayName"] = name
		}
		payload["PlayerProfile"] = prof
	}
	return payload
}

func (s *playfabStub) combinedInfo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TitleID               string                    `json:"TitleId"`
		PlayFabID             string                    `json:"PlayFabId"`
		InfoRequestParameters *playfabInfoRequestParams `json:"InfoRequestParameters"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	cred, ok := s.credentialFromTicket(r)
	if !ok {
		pid := in.PlayFabID
		if pid == "" {
			pid, _ = playfabID("custom", "anonymous")
		}
		cred.Subject = pid
	}
	payload := s.buildCombinedInfoPayload(r.Context(), cred, in.InfoRequestParameters)
	playfabSuccess(w, map[string]any{
		"PlayFabId":         cred.Subject,
		"InfoResultPayload": payload,
		"SettingsForUser":   map[string]bool{"NeedsAttribution": false},
	})
}

func (s *playfabStub) accountInfo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TitleID   string `json:"TitleId"`
		PlayFabID string `json:"PlayFabId"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	pid := in.PlayFabID
	if c, ok := s.credentialFromTicket(r); ok {
		pid = c.Subject
	}
	if pid == "" {
		pid, _ = playfabID("custom", "anonymous")
	}
	acct := map[string]any{"PlayFabId": pid}
	if name := s.userData.getDisplayName(pid); name != "" {
		acct["TitleInfo"] = map[string]any{"DisplayName": name}
	}
	playfabSuccess(w, map[string]any{
		"AccountInfo": acct,
	})
}

func (s *playfabStub) entityToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Entity *playfabEntityKey `json:"Entity"`
	}
	if !playfabDecode(w, r, &in) {
		return
	}
	now := s.now().UTC().Truncate(time.Second)
	pid, eid := playfabID("custom", "anonymous")
	cred := playfabCredential{Subject: pid, Entity: eid}
	if ticket := sessionTicketHeader(r); ticket != "" {
		if c, ok := s.verify(ticket, "session", now); ok {
			cred = c
		}
	} else if entities := r.Header.Values("X-EntityToken"); len(entities) == 1 {
		if c, ok := s.verify(entities[0], "entity", now); ok {
			cred = c
		}
	}
	if in.Entity != nil && in.Entity.ID != "" && in.Entity.ID != cred.Entity {
		playfabFailure(w, 403, "NotAuthenticated", 1074, "Requested entity does not match this credential.")
		return
	}
	token, expiry, _ := s.issue(cred, "entity", now)
	playfabSuccess(w, playfabEntityResult{
		Entity:          playfabEntityKey{ID: cred.Entity, Type: "title_player_account"},
		EntityToken:     token,
		TokenExpiration: expiry,
	})
}

// sessionTicketHeader returns the PlayFab session ticket from either
// X-Authorization (used by the UE4 PlayFab Client SDK) or X-Authentication.
func sessionTicketHeader(r *http.Request) string {
	if vals := r.Header.Values("X-Authorization"); len(vals) == 1 && vals[0] != "" {
		return vals[0]
	}
	if vals := r.Header.Values("X-Authentication"); len(vals) == 1 && vals[0] != "" {
		return vals[0]
	}
	return ""
}

func (s *playfabStub) credentialFromTicket(r *http.Request) (playfabCredential, bool) {
	ticket := sessionTicketHeader(r)
	if ticket == "" {
		return playfabCredential{}, false
	}
	return s.verify(ticket, "session", s.now().UTC())
}

const playfabTokenLifetime = time.Hour

type playfabCredential struct {
	Audience   string `json:"aud"`
	Subject    string `json:"sub"`
	Entity     string `json:"entity"`
	AccountID  string `json:"acct,omitempty"`
	BaasUserID string `json:"baas,omitempty"`
	Issued     int64  `json:"iat"`
	Expiry     int64  `json:"exp"`
}

func playfabTokenPrefix(audience string) string {
	if audience == "session" {
		return "oast1"
	}
	return "oaet1"
}

func (s *playfabStub) issue(c playfabCredential, audience string, now time.Time) (string, time.Time, error) {
	expiry := now.Add(playfabTokenLifetime)
	c.Audience = audience
	c.Issued = now.Unix()
	c.Expiry = expiry.Unix()
	b, err := json.Marshal(c)
	if err != nil {
		return "", time.Time{}, err
	}
	input := playfabTokenPrefix(audience) + "." + base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), expiry, nil
}

func (s *playfabStub) verify(token, audience string, now time.Time) (playfabCredential, bool) {
	if len(token) > 8192 {
		return playfabCredential{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != playfabTokenPrefix(audience) {
		return playfabCredential{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return playfabCredential{}, false
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return playfabCredential{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return playfabCredential{}, false
	}
	var c playfabCredential
	if json.Unmarshal(raw, &c) != nil || c.Audience != audience {
		return playfabCredential{}, false
	}
	if now.Unix() > c.Expiry || c.Subject == "" || c.Entity == "" {
		return playfabCredential{}, false
	}
	return c, true
}
