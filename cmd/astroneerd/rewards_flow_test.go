package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestCatalogEmbeddedAndBundleExpansion(t *testing.T) {
	cat := loadAstroCatalog()
	if len(cat.items) != 605 {
		t.Fatalf("catalog items = %d, want 605", len(cat.items))
	}
	if p := cat.byID["Palette_Character_Anniversary_1"]; p == nil || !strings.HasSuffix(p.AssetPath, ".Palette_Character_Anniversary_1") {
		t.Fatalf("Palette_Character_Anniversary_1 asset_path = %+v, want .Palette_Character_Anniversary_1 suffix", p)
	}
	if b10 := cat.byID["10yrAnniBundle"]; b10 == nil || len(b10.BundledItems) != 3 {
		t.Fatalf("10yrAnniBundle = %+v, want 3 bundled items", b10)
	}
	b, ok := cat.byID["BoxBotBundle"]
	if !ok {
		t.Fatal("BoxBotBundle missing from catalog")
	}
	if len(b.BundledItems) != 3 {
		t.Fatalf("BoxBotBundle bundled_items = %v, want 3 items", b.BundledItems)
	}
	inv := cat.buildInventoryInstances([]string{"BoxBotBundle"})
	ids := map[string]bool{}
	for _, it := range inv {
		ids[it["ItemId"].(string)] = true
	}
	for _, want := range []string{"BoxBotBundle", "BoxBotSuit", "Palette_Character_Metal_Red", "Visor_PAL_Red"} {
		if !ids[want] {
			t.Errorf("expanded inventory missing %s (got %v)", want, ids)
		}
	}
}

func TestNXIdentityAndRewardsPurchaseFlow(t *testing.T) {
	const (
		nxKey      = "test-nx-key"
		rewardsKey = "test-rewards-key"
		baasID     = "baas-user-42"
		acctID     = "11111111-2222-3333-4444-555555555555"
	)

	nxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/switch/identity" || r.Header.Get("X-Internal-Key") != nxKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var in struct {
			IDToken string `json:"id_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch in.IDToken {
		case "valid-jwt-1", "valid-jwt-2":
			_ = json.NewEncoder(w).Encode(nxIdentity{
				PID:           1001,
				AccountID:     acctID,
				BaasUserID:    baasID,
				Nickname:      "AstroTester",
				ApplicationID: "0100E63013E60000",
			})
		case "wrong-title-jwt":
			_ = json.NewEncoder(w).Encode(nxIdentity{
				PID:           1001,
				AccountID:     acctID,
				BaasUserID:    baasID,
				ApplicationID: "0100000000000000",
			})
		case "locked-jwt":
			http.Error(w, "locked", http.StatusForbidden)
		default:
			http.Error(w, "rejected", http.StatusUnauthorized)
		}
	}))
	defer nxSrv.Close()

	var (
		mu      sync.Mutex
		balance int64 = 250
		owned         = map[string]bool{}
	)
	rewSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != rewardsKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/internal/v1/adapter/inventory":
			ownList := make([]rewardsOwned, 0, len(owned))
			for ref := range owned {
				ownList = append(ownList, rewardsOwned{GameRef: ref, Slot: "bundle"})
			}
			_ = json.NewEncoder(w).Encode(rewardsInventory{
				Account: acctID,
				Balance: balance,
				Game:    "astroneer",
				Base:    []rewardsRef{{GameRef: "OGSuit", Slot: "suit"}},
				Owned:   ownList,
			})
		case "/internal/v1/adapter/shop":
			_ = json.NewEncoder(w).Encode(rewardsShop{
				Game:    "astroneer",
				Account: acctID,
				Balance: balance,
				Items: []rewardsShopItem{
					{GameRef: "BoxBotBundle", Slot: "bundle", Name: "Automaton Bundle", Price: 220, Owned: owned["BoxBotBundle"]},
					{GameRef: "RetroSuit", Slot: "suit", Name: "Retro Suit", Price: 120, Owned: owned["RetroSuit"]},
				},
			})
		case "/internal/v1/adapter/redeem":
			var in struct {
				GameRef       string `json:"game_ref"`
				ExpectedPrice int    `json:"expected_price"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if owned[in.GameRef] {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "owned", "error": "already owned"})
				return
			}
			if balance < int64(in.ExpectedPrice) {
				w.WriteHeader(http.StatusPaymentRequired)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "insufficient", "error": "not enough points"})
				return
			}
			balance -= int64(in.ExpectedPrice)
			owned[in.GameRef] = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer rewSrv.Close()

	cfg := &Config{
		TitleID:       "0100E63013E60000",
		NXInternalURL: nxSrv.URL,
		NXInternalKey: nxKey,
		RewardsURL:    rewSrv.URL,
		RewardsKey:    rewardsKey,
		RewardsGame:   "astroneer",
		StateDir:      t.TempDir(),
	}
	stub := newPlayFabStub(cfg)

	// Two different JWTs for the same BAAS user must resolve to the same PlayFabId.
	w1 := doPlayFab(t, stub, "5EA1.playfabapi.com", "/Client/LoginWithNintendoServiceAccount",
		`{"TitleId":"5EA1","IdentityToken":"valid-jwt-1","CreateAccount":true}`)
	w2 := doPlayFab(t, stub, "5EA1.playfabapi.com", "/Client/LoginWithNintendoServiceAccount",
		`{"TitleId":"5EA1","IdentityToken":"valid-jwt-2","CreateAccount":true}`)
	if w1.Code != 200 || w2.Code != 200 {
		t.Fatalf("login failed: %d / %d", w1.Code, w2.Code)
	}
	var l1, l2 struct {
		PlayFabID     string `json:"PlayFabId"`
		SessionTicket string `json:"SessionTicket"`
	}
	_ = json.Unmarshal(decodeEnvelope(t, w1).Data, &l1)
	_ = json.Unmarshal(decodeEnvelope(t, w2).Data, &l2)
	if l1.PlayFabID != l2.PlayFabID {
		t.Fatalf("PlayFabId changed across JWT refresh: %s vs %s", l1.PlayFabID, l2.PlayFabID)
	}

	// Wrong title & locked account must be rejected.
	if w := doPlayFab(t, stub, "5EA1.playfabapi.com", "/Client/LoginWithNintendoServiceAccount", `{"IdentityToken":"wrong-title-jwt"}`); w.Code != 400 {
		t.Fatalf("wrong title status = %d, want 400", w.Code)
	}
	if w := doPlayFab(t, stub, "5EA1.playfabapi.com", "/Client/LoginWithNintendoServiceAccount", `{"IdentityToken":"locked-jwt"}`); w.Code != 403 {
		t.Fatalf("locked status = %d, want 403", w.Code)
	}

	authPost := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://5EA1.playfabapi.com"+path, strings.NewReader(body))
		r.Host = "5EA1.playfabapi.com"
		// UE4 PlayFab Client SDK sends SessionTicket via X-Authorization.
		r.Header.Set("X-Authorization", l1.SessionTicket)
		w := httptest.NewRecorder()
		stub.ServeHTTP(w, r)
		return w
	}

	// CurrencyStore must be empty (no real-money QBITS packs).
	wc := authPost("/Client/GetStoreItems", `{"CatalogVersion":"astro","StoreId":"SwitchCurrencyStore"}`)
	if wc.Code != 200 {
		t.Fatalf("CurrencyStore status %d", wc.Code)
	}
	var cStore struct {
		Store []any `json:"Store"`
	}
	_ = json.Unmarshal(decodeEnvelope(t, wc).Data, &cStore)
	if len(cStore.Store) != 0 {
		t.Fatalf("CurrencyStore must be empty, got %d items", len(cStore.Store))
	}

	// ItemStore must list Rewards offers.
	wi := authPost("/Client/GetStoreItems", `{"CatalogVersion":"astro","StoreId":"SwitchItemStore"}`)
	var iStore struct {
		Store []struct {
			ItemID string         `json:"ItemId"`
			Prices map[string]int `json:"VirtualCurrencyPrices"`
		} `json:"Store"`
	}
	_ = json.Unmarshal(decodeEnvelope(t, wi).Data, &iStore)
	if len(iStore.Store) != 2 || iStore.Store[0].Prices["QB"] != 220 {
		t.Fatalf("ItemStore unexpected: %+v", iStore.Store)
	}

	// Purchase BoxBotBundle (220 QB) -> must return bundle + 3 child items and deduct balance to 30.
	wp := authPost("/Client/PurchaseItem", `{"ItemId":"BoxBotBundle","VirtualCurrency":"QB","Price":220,"CatalogVersion":"astro"}`)
	if wp.Code != 200 {
		t.Fatalf("PurchaseItem BoxBotBundle: status %d (%s)", wp.Code, wp.Body.String())
	}
	var purch struct {
		Items []struct {
			ItemID string `json:"ItemId"`
		} `json:"Items"`
	}
	_ = json.Unmarshal(decodeEnvelope(t, wp).Data, &purch)
	if len(purch.Items) != 4 {
		t.Fatalf("PurchaseItem bundle returned %d items, want 4 (%+v)", len(purch.Items), purch.Items)
	}

	// Inventory must now reflect 30 QB and expanded BoxBotSuit.
	winv := authPost("/Client/GetUserInventory", `{}`)
	var inv struct {
		VirtualCurrency map[string]int `json:"VirtualCurrency"`
		Inventory       []struct {
			ItemID string `json:"ItemId"`
		} `json:"Inventory"`
	}
	_ = json.Unmarshal(decodeEnvelope(t, winv).Data, &inv)
	if inv.VirtualCurrency["QB"] != 30 {
		t.Fatalf("balance after purchase = %d, want 30", inv.VirtualCurrency["QB"])
	}
	hasSuit := false
	for _, it := range inv.Inventory {
		if it.ItemID == "BoxBotSuit" {
			hasSuit = true
		}
	}
	if !hasSuit {
		t.Fatalf("inventory missing expanded BoxBotSuit: %+v", inv.Inventory)
	}

	// Buying RetroSuit (120 QB) with only 30 QB remaining must return InsufficientFunds.
	wfail := authPost("/Client/PurchaseItem", `{"ItemId":"RetroSuit","VirtualCurrency":"QB","Price":120,"CatalogVersion":"astro"}`)
	if wfail.Code != 400 || decodeEnvelope(t, wfail).Error != "InsufficientFunds" {
		t.Fatalf("expected InsufficientFunds, got %d %s", wfail.Code, wfail.Body.String())
	}

	// UpdateUserData must persist across restarts and be erasable via account ID.
	if wu := authPost("/Client/UpdateUserData", `{"Data":{"Outfits":"{\"slot0\":\"BoxBotSuit\"}"}}`); wu.Code != 200 {
		t.Fatalf("UpdateUserData status %d", wu.Code)
	}
	reloaded := newUserDataStore(cfg.StateDir)
	gotData, ver := reloaded.get(l1.PlayFabID, []string{"Outfits"})
	if ver == 0 || gotData["Outfits"].Value != `{"slot0":"BoxBotSuit"}` {
		t.Fatalf("persisted UserData mismatch: ver=%d data=%+v", ver, gotData)
	}
	if removed := reloaded.eraseAccount(acctID); removed != 1 {
		t.Fatalf("eraseAccount removed %d, want 1", removed)
	}
}
