package main

import (
	_ "embed"
	"encoding/json"
	"log"
)

//go:embed catalog_data.json
var embeddedCatalogJSON []byte

type astroCatalogEntry struct {
	ItemID             string   `json:"item_id"`
	DisplayName        string   `json:"display_name"`
	ItemClass          string   `json:"item_class"`
	AssetPath          string   `json:"asset_path"`
	Origin             string   `json:"origin"`
	DefaultPrice       int      `json:"default_price"`
	Tags               []string `json:"tags,omitempty"`
	FeaturedBackground string   `json:"featured_background,omitempty"`
	BundledItems       []string `json:"bundled_items,omitempty"`

	// Precomputed PlayFab CustomData map and JSON string.
	customDataMap  map[string]string
	customDataJSON string
}

type astroCatalog struct {
	items []astroCatalogEntry
	byID  map[string]*astroCatalogEntry
}

func loadAstroCatalog() *astroCatalog {
	var entries []astroCatalogEntry
	if err := json.Unmarshal(embeddedCatalogJSON, &entries); err != nil {
		log.Fatalf("[astroneer] embedded catalog_data.json invalid: %v", err)
	}
	c := &astroCatalog{
		items: entries,
		byID:  make(map[string]*astroCatalogEntry, len(entries)),
	}
	for i := range c.items {
		e := &c.items[i]
		m := map[string]string{"AssetPath": e.AssetPath}
		if e.FeaturedBackground != "" {
			m["FeaturedBackground"] = e.FeaturedBackground
		}
		e.customDataMap = m
		raw, _ := json.Marshal(m)
		e.customDataJSON = string(raw)
		c.byID[e.ItemID] = e
	}
	return c
}

// buildPlayFabCatalog constructs the PlayFab GetCatalogItems payload. If
// livePrices is non-nil (populated from OpenPak Rewards), each offer's live
// point cost overrides the embedded default price.
func (c *astroCatalog) buildPlayFabCatalog(catVer string, livePrices map[string]int) []map[string]any {
	if catVer == "" {
		catVer = astroCatalogVer
	}
	out := make([]map[string]any, 0, len(c.items))
	for i := range c.items {
		e := &c.items[i]
		price := e.DefaultPrice
		if livePrices != nil {
			if p, ok := livePrices[e.ItemID]; ok {
				price = p
			}
		}
		item := map[string]any{
			"ItemId":                e.ItemID,
			"ItemClass":             e.ItemClass,
			"CatalogVersion":        catVer,
			"DisplayName":           e.DisplayName,
			"CustomData":            e.customDataJSON,
			"VirtualCurrencyPrices": map[string]int{astroCurrency: price},
			"CanBecomeCharacter":    false,
			"IsStackable":           false,
			"IsTradable":            false,
			"IsLimitedEdition":      false,
		}
		if len(e.Tags) > 0 {
			item["Tags"] = e.Tags
		}
		if len(e.BundledItems) > 0 {
			item["Bundle"] = map[string]any{
				"BundledItems": e.BundledItems,
			}
		}
		out = append(out, item)
	}
	return out
}

// buildPlayFabStore constructs the PlayFab GetStoreItems Store array for
// EXO Outfitters. When offers is non-nil (Rewards connected), only active
// Rewards shop items are listed with their live Rewards prices.
func (c *astroCatalog) buildPlayFabStore(offers []rewardsShopItem) []map[string]any {
	out := make([]map[string]any, 0, len(c.items))
	if offers != nil {
		for _, off := range offers {
			e, ok := c.byID[off.GameRef]
			if !ok {
				continue
			}
			// Photo filters are not EXO Outfitters store categories; keep them
			// in catalog & Rewards web shop, and skip unknown store classes if needed.
			entry := map[string]any{
				"ItemId":                e.ItemID,
				"VirtualCurrencyPrices": map[string]int{astroCurrency: off.Price},
				"CustomData":            e.customDataMap,
			}
			out = append(out, entry)
		}
		return out
	}
	// Fallback when Rewards is not configured (local tests).
	for i := range c.items {
		e := &c.items[i]
		if e.Origin == "base" || e.DefaultPrice <= 0 {
			continue
		}
		out = append(out, map[string]any{
			"ItemId":                e.ItemID,
			"VirtualCurrencyPrices": map[string]int{astroCurrency: e.DefaultPrice},
			"CustomData":            e.customDataMap,
		})
	}
	return out
}

// buildInventoryInstances expands base + owned Rewards refs (including every
// item inside any owned bundle!) into PlayFab ItemInstance objects.
func (c *astroCatalog) buildInventoryInstances(refs []string) []map[string]any {
	seen := make(map[string]bool, len(refs)*2)
	out := make([]map[string]any, 0, len(refs))
	addOne := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		e := c.byID[id]
		inst := map[string]any{
			"ItemId":         id,
			"ItemInstanceId": id,
			"CatalogVersion": astroCatalogVer,
		}
		if e != nil {
			inst["ItemClass"] = e.ItemClass
			inst["DisplayName"] = e.DisplayName
			inst["CustomData"] = e.customDataMap
		}
		out = append(out, inst)
	}
	for _, ref := range refs {
		addOne(ref)
		if e := c.byID[ref]; e != nil && len(e.BundledItems) > 0 {
			for _, child := range e.BundledItems {
				addOne(child)
			}
		}
	}
	return out
}

// buildPurchaseInstances returns the PlayFab PurchaseItem Items array for a
// purchased item or bundle (expanding bundle contents so the client unlocks
// every bundled cosmetic immediately).
func (c *astroCatalog) buildPurchaseInstances(itemID, catVer string, price int) []map[string]any {
	if catVer == "" {
		catVer = astroCatalogVer
	}
	e := c.byID[itemID]
	primary := map[string]any{
		"ItemId":         itemID,
		"ItemInstanceId": itemID,
		"CatalogVersion": catVer,
		"UnitCurrency":   astroCurrency,
		"UnitPrice":      price,
	}
	if e != nil {
		primary["ItemClass"] = e.ItemClass
		primary["DisplayName"] = e.DisplayName
		primary["CustomData"] = e.customDataMap
	}
	out := []map[string]any{primary}
	if e != nil && len(e.BundledItems) > 0 {
		for _, childID := range e.BundledItems {
			ce := c.byID[childID]
			child := map[string]any{
				"ItemId":           childID,
				"ItemInstanceId":   childID,
				"CatalogVersion":   catVer,
				"BundleParent":     itemID,
				"UnitCurrency":     astroCurrency,
				"UnitPrice":        0,
			}
			if ce != nil {
				child["ItemClass"] = ce.ItemClass
				child["DisplayName"] = ce.DisplayName
				child["CustomData"] = ce.customDataMap
			}
			out = append(out, child)
		}
	}
	return out
}

// titleDataMap returns the PlayFab GetTitleData key/value map ASTRONEER reads
// on startup to locate its Switch EXO Outfitters stores and event schedule.
// Note: UpsellWidgetData must be a JSON array ("[]"); returning "{}" fails
// TitleData parsing and causes the client to discard the entire response
// (including "stores").
func astroTitleDataMap() map[string]string {
	stores, _ := json.Marshal([]map[string]string{
		{
			"Platform":      "SWITCH",
			"CurrencyStore": "SwitchCurrencyStore",
			"ItemStore":     "SwitchItemStore",
		},
		{
			"Platform":      "Switch",
			"CurrencyStore": "SwitchCurrencyStore",
			"ItemStore":     "SwitchItemStore",
		},
		{
			"Platform":      "Nintendo",
			"CurrencyStore": "SwitchCurrencyStore",
			"ItemStore":     "SwitchItemStore",
		},
		{
			"Platform":      "NintendoSwitch",
			"CurrencyStore": "SwitchCurrencyStore",
			"ItemStore":     "SwitchItemStore",
		},
		{
			"Platform":      "Windows",
			"CurrencyStore": "SwitchCurrencyStore",
			"ItemStore":     "SwitchItemStore",
		},
	})
	return map[string]string{
		"stores":                             string(stores),
		"events":                             "[]",
		"ExperimentalSettingsVisibilityData": "{}",
		"UpsellWidgetData":                   "[]",
	}
}

// astroTitleNews returns a live player-friendly MOTD in ASTRONEER's
// AstroMessageOfTheDayData JSON schema (Version 4 / 5 are accepted by
// v1.44.3.0) so the main menu shows live OpenPak community news instead of
// the offline fallback message.
func astroTitleNews() []map[string]any {
	en := map[string]any{
		"Title": "WELCOME TO OPENPAK",
		"Messages": []string{
			"Online co-op with friends and EXO Outfitters are live on OpenPak!",
			"Your QBITS balance is powered by OpenPak Rewards — earn points by playing and unlock suits, palettes, visors, hats, masks, emotes, and bundles in EXO Outfitters or at openpak.org/account/rewards.",
		},
		"LinkText": "",
		"URL":      "",
	}
	body, _ := json.Marshal(map[string]any{
		"Version":                 4,
		"MotDAssociatedReleaseID": "Invalid",
		"AssociatedReleaseID":     "Invalid",
		"WidgetType":              "None",
		"Content": map[string]any{
			"en":    en,
			"en-US": en,
			"en-GB": en,
		},
	})
	return []map[string]any{
		{
			"NewsId":    "openpak-motd-1",
			"Timestamp": "2026-12-19T00:00:00Z",
			"Title":     "OpenPak Community News",
			"Body":      string(body),
		},
	}
}
