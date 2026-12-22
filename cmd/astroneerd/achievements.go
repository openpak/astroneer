package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	astroAchNetwork       = "switch"
	astroAchTitleName     = "ASTRONEER"
	achServicePathPrefix  = "/openpak.achievements.v1.Achievements/"
)

// astroAchievement is one parsed achievement unlock reported by ASTRONEER.
type astroAchievement struct {
	ID          string
	Name        string
	Description string
}

// achievementsSink is the subset of openpak-achievements used by astroneerd.
type achievementsSink interface {
	Record(ctx context.Context, titleID, accountID string, items []astroAchievement, at time.Time) error
}

// achievementsClient is a dependency-free HTTP/2 gRPC client for openpak-achievements.
type achievementsClient struct {
	base    string
	key     string
	http    *http.Client
	timeout time.Duration
}

func newAchievementsClient(addr, key string) *achievementsClient {
	addr = strings.TrimSpace(addr)
	key = strings.TrimSpace(key)
	if addr == "" || key == "" {
		return nil
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		log.Printf("[astroneer] !! bad achievements addr %q (disabled)", addr)
		return nil
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP2(true)
	tr.Protocols.SetUnencryptedHTTP2(true)
	return &achievementsClient{
		base:    strings.TrimRight(addr, "/"),
		key:     key,
		http:    &http.Client{Transport: tr},
		timeout: 5 * time.Second,
	}
}

// Record upserts any provided catalogue names and records idempotent unlocks.
func (c *achievementsClient) Record(ctx context.Context, titleID, accountID string, items []astroAchievement, at time.Time) error {
	if c == nil || titleID == "" || accountID == "" || len(items) == 0 {
		return nil
	}
	var catReq achPB
	catReq.msg(1, achEncodeRef(astroAchNetwork, titleID))
	catReq.str(2, astroAchTitleName)
	hasCat := false
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		if it.Name != "" || it.Description != "" {
			var m achPB
			m.str(1, it.ID)
			m.str(4, it.Name)
			m.str(5, it.Description)
			catReq.msg(4, m)
			hasCat = true
		}
	}
	if hasCat {
		if _, err := c.call(ctx, "UpsertCatalogue", catReq); err != nil {
			log.Printf("[astroneer] achievements catalogue upsert failed: %v", err)
		}
	}

	var unlReq achPB
	unlReq.msg(1, achEncodeRef(astroAchNetwork, titleID))
	unlReq.str(2, accountID)
	unix := at.UTC().Unix()
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		var u achPB
		u.str(1, it.ID)
		u.varint(2, uint64(unix))
		u.varint(3, 100)
		unlReq.msg(3, u)
	}
	_, err := c.call(ctx, "Unlock", unlReq)
	return err
}

func (c *achievementsClient) call(ctx context.Context, method string, payload []byte) ([]byte, error) {
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	frame := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+achServicePathPrefix+method, bytes.NewReader(frame))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("x-internal-key", c.key)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	st, msg := resp.Trailer.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Message")
	if st == "" {
		st, msg = resp.Header.Get("Grpc-Status"), resp.Header.Get("Grpc-Message")
	}
	if st == "" {
		return nil, errors.New("achievements: response without grpc-status")
	}
	code, err := strconv.Atoi(st)
	if err != nil {
		return nil, errors.New("achievements: bad grpc-status")
	}
	if code != 0 {
		return nil, fmt.Errorf("achievements: grpc status %d: %s", code, msg)
	}
	if len(body) < 5 || body[0] != 0 {
		return nil, errors.New("achievements: bad message frame")
	}
	if n := binary.BigEndian.Uint32(body[1:5]); int(n) != len(body)-5 {
		return nil, errors.New("achievements: bad message length")
	}
	return body[5:], nil
}

func achEncodeRef(network, title string) achPB {
	var r achPB
	r.str(1, network)
	r.str(2, title)
	return r
}

type achPB []byte

func (p *achPB) str(field int, s string) {
	if s == "" {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(s)))
	*p = append(*p, s...)
}

func (p *achPB) msg(field int, b []byte) {
	if len(b) == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(b)))
	*p = append(*p, b...)
}

func (p *achPB) varint(field int, v uint64) {
	if v == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3)
	*p = binary.AppendUvarint(*p, v)
}

// extractAstroneerAchievements pulls achievement IDs (and optional display names)
// from a PlayFab CloudScript FunctionParameter or PlayerEvent Body map.
func extractAstroneerAchievements(params map[string]any) []astroAchievement {
	if len(params) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []astroAchievement
	add := func(id, name, desc string) {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > 256 || seen[id] {
			return
		}
		seen[id] = true
		name = strings.TrimSpace(name)
		if name == "" {
			name = humanizeAchievementID(id)
		}
		out = append(out, astroAchievement{ID: id, Name: name, Description: strings.TrimSpace(desc)})
	}

	var parseVal func(v any)
	parseVal = func(v any) {
		switch x := v.(type) {
		case string:
			add(x, "", "")
		case []any:
			for _, elem := range x {
				parseVal(elem)
			}
		case map[string]any:
			id := firstString(x, "achievementId", "achievement_id", "AchievementId", "achievement", "Achievement", "id", "Id", "ID", "key", "Key", "tag", "Tag", "achievementName", "achievement_name", "AchievementName", "name", "Name")
			name := firstString(x, "displayName", "DisplayName", "title", "Title", "achievementName", "achievement_name", "AchievementName", "name", "Name")
			desc := firstString(x, "description", "Description")
			if id != "" {
				if name == id {
					name = ""
				}
				add(id, name, desc)
			}
		}
	}

	// Check list fields first, then single-value fields.
	for _, k := range []string{"achievements", "Achievements", "achievementIds", "achievement_ids", "AchievementIds", "achievementNames", "AchievementNames", "unlocked", "ids", "Ids"} {
		if v, ok := params[k]; ok {
			parseVal(v)
		}
	}
	if len(out) == 0 {
		parseVal(params)
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// humanizeAchievementID turns UE4 enum/key identifiers like "EAstroAchievement::VisitSylva"
// or "visit_sylva" into "Visit Sylva".
func humanizeAchievementID(id string) string {
	s := id
	if i := strings.LastIndex(s, "::"); i >= 0 {
		s = s[i+2:]
	}
	s = strings.TrimPrefix(s, "ACH_")
	s = strings.TrimPrefix(s, "AstroAchievement_")
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "-", " ")
	var b strings.Builder
	var prev rune
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(prev) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = r
	}
	words := strings.Fields(b.String())
	for i, w := range words {
		rs := []rune(w)
		if len(rs) > 0 && unicode.IsLower(rs[0]) {
			rs[0] = unicode.ToUpper(rs[0])
			words[i] = string(rs)
		}
	}
	return strings.Join(words, " ")
}
