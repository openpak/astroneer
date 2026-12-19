package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	rewardsNamespace = "switch"
	astroCurrency    = "QB"
	astroCatalogVer  = "astro"
)

type rewardsClient struct {
	baseURL string
	key     string
	game    string
	client  *http.Client
}

func newRewardsClient(baseURL, key, game string) *rewardsClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	key = strings.TrimSpace(key)
	game = strings.TrimSpace(game)
	if baseURL == "" || key == "" || game == "" {
		return nil
	}
	return &rewardsClient{
		baseURL: baseURL,
		key:     key,
		game:    game,
		client: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type rewardsRef struct {
	GameRef string `json:"game_ref"`
	Slot    string `json:"slot"`
}

type rewardsOwned struct {
	GameRef    string `json:"game_ref"`
	Slot       string `json:"slot"`
	ItemID     string `json:"item"`
	Source     string `json:"source"`
	AcquiredAt string `json:"acquired_at"`
}

type rewardsInventory struct {
	WalletRev int64             `json:"wallet_rev"`
	Account   string            `json:"account"`
	Balance   int64             `json:"balance"`
	Game      string            `json:"game"`
	Rev       int64             `json:"rev"`
	Frozen    bool              `json:"frozen"`
	Owned     []rewardsOwned    `json:"owned"`
	Equipped  map[string]string `json:"equipped"`
	Base      []rewardsRef      `json:"base"`
}

type rewardsShopItem struct {
	Item    string   `json:"item"`
	Game    string   `json:"game"`
	GameRef string   `json:"game_ref"`
	Slot    string   `json:"slot"`
	Name    string   `json:"name"`
	Price   int      `json:"price"`
	Owned   bool     `json:"owned"`
	Locked  []string `json:"locked"`
}

type rewardsShop struct {
	Game      string            `json:"game"`
	Account   string            `json:"account"`
	Balance   int64             `json:"balance"`
	WalletRev int64             `json:"wallet_rev"`
	Items     []rewardsShopItem `json:"items"`
}

type rewardsRefusal struct {
	Status  int
	Code    string
	Message string
}

func (e *rewardsRefusal) Error() string {
	return fmt.Sprintf("rewards refusal (%d %s): %s", e.Status, e.Code, e.Message)
}

func (c *rewardsClient) inventory(ctx context.Context, baasUserID string) (rewardsInventory, error) {
	var out rewardsInventory
	q := url.Values{}
	q.Set("namespace", rewardsNamespace)
	q.Set("subject", baasUserID)
	q.Set("game", c.game)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/adapter/inventory?"+q.Encode(), nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, parseRewardsError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

func (c *rewardsClient) shop(ctx context.Context, baasUserID string) (rewardsShop, error) {
	var out rewardsShop
	q := url.Values{}
	q.Set("namespace", rewardsNamespace)
	q.Set("subject", baasUserID)
	q.Set("game", c.game)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/adapter/shop?"+q.Encode(), nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, parseRewardsError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}

func (c *rewardsClient) redeem(ctx context.Context, baasUserID, gameRef, transID string, expectedPrice int) error {
	payload := map[string]any{
		"namespace":      rewardsNamespace,
		"subject":        baasUserID,
		"game":           c.game,
		"game_ref":       gameRef,
		"expected_price": expectedPrice,
		"trans_id":       transID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/adapter/redeem", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	return parseRewardsError(resp)
}

func parseRewardsError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return &rewardsRefusal{
			Status:  resp.StatusCode,
			Code:    e.Code,
			Message: e.Error,
		}
	}
	return errors.New("rewards service unavailable")
}
