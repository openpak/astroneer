package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type recordedAstro struct {
	titleID   string
	accountID string
	items     []astroAchievement
}

type fakeAstroAchievements struct {
	calls []recordedAstro
}

func (f *fakeAstroAchievements) Record(_ context.Context, titleID, accountID string, items []astroAchievement, _ time.Time) error {
	f.calls = append(f.calls, recordedAstro{titleID: titleID, accountID: accountID, items: items})
	return nil
}

func TestExtractAstroneerAchievements(t *testing.T) {
	items := extractAstroneerAchievements(map[string]any{
		"achievements": []any{
			"EAstroAchievement::VisitSylva",
			map[string]any{"achievementId": "planet_core", "displayName": "Journey to the Center", "description": "Activate a planetary core."},
		},
	})
	if len(items) != 2 {
		t.Fatalf("got %d items: %+v", len(items), items)
	}
	if items[0].ID != "EAstroAchievement::VisitSylva" || items[0].Name != "Visit Sylva" {
		t.Fatalf("item[0]=%+v", items[0])
	}
	if items[1].ID != "planet_core" || items[1].Name != "Journey to the Center" || items[1].Description != "Activate a planetary core." {
		t.Fatalf("item[1]=%+v", items[1])
	}
}

func TestAstroneerCloudScriptAndEventsRecordAchievements(t *testing.T) {
	const acct = "11111111-1111-1111-1111-111111111111"
	cfg := &Config{TitleID: "0100E63013E60000"}
	pf := newPlayFabStub(cfg)
	fake := &fakeAstroAchievements{}
	pf.achievements = fake

	now := time.Unix(1700000000, 0).UTC()
	pf.now = func() time.Time { return now }

	sessTok, _, err := pf.issue(playfabCredential{
		Subject:    "PFTEST1",
		Entity:     "ENTTEST1",
		AccountID:  acct,
		BaasUserID: "0123456789abcdef",
	}, "session", now)
	if err != nil {
		t.Fatal(err)
	}
	entTok, _, err := pf.issue(playfabCredential{
		Subject:    "PFTEST1",
		Entity:     "ENTTEST1",
		AccountID:  acct,
		BaasUserID: "0123456789abcdef",
	}, "entity", now)
	if err != nil {
		t.Fatal(err)
	}

	// 1. ExecuteCloudScript grantAchievementRewards.
	body, _ := json.Marshal(map[string]any{
		"FunctionName": "grantAchievementRewards",
		"FunctionParameter": map[string]any{
			"achievementId": "EAstroAchievement::AwakenSylva",
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/Client/ExecuteCloudScript", bytes.NewReader(body))
	req.Header.Set("X-Authorization", sessTok)
	rec := httptest.NewRecorder()
	pf.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cloudscript status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. WritePlayerEvent achievement event.
	evBody, _ := json.Marshal(map[string]any{
		"EventName": "player_achievement_unlocked",
		"Body":      map[string]any{"achievement": "first_shuttle"},
	})
	req = httptest.NewRequest(http.MethodPost, "/Client/WritePlayerEvent", bytes.NewReader(evBody))
	req.Header.Set("X-Authorization", sessTok)
	rec = httptest.NewRecorder()
	pf.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("writePlayerEvent status=%d", rec.Code)
	}

	// 3. Event/WriteEvents batch with entity token.
	batchBody, _ := json.Marshal(map[string]any{
		"Events": []any{
			map[string]any{"Name": "achievement_earned", "Payload": map[string]any{"id": "visit_desolo"}},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/Event/WriteEvents", bytes.NewReader(batchBody))
	req.Header.Set("X-EntityToken", entTok)
	rec = httptest.NewRecorder()
	pf.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("writeEvents status=%d", rec.Code)
	}

	if len(fake.calls) != 3 {
		t.Fatalf("want 3 achievement calls, got %d: %+v", len(fake.calls), fake.calls)
	}
	if fake.calls[0].accountID != acct || fake.calls[0].items[0].ID != "EAstroAchievement::AwakenSylva" || fake.calls[0].items[0].Name != "Awaken Sylva" {
		t.Fatalf("call[0]=%+v", fake.calls[0])
	}
	if fake.calls[1].items[0].ID != "first_shuttle" || fake.calls[1].items[0].Name != "First Shuttle" {
		t.Fatalf("call[1]=%+v", fake.calls[1])
	}
	if fake.calls[2].items[0].ID != "visit_desolo" || fake.calls[2].items[0].Name != "Visit Desolo" {
		t.Fatalf("call[2]=%+v", fake.calls[2])
	}
}

func TestAchievementsClientGRPCWire(t *testing.T) {
	const wantKey = "test-achievements-key-0123456789abcdef"
	var methods []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-internal-key") != wantKey {
			t.Errorf("bad key %q", r.Header.Get("x-internal-key"))
		}
		_, _ = io.ReadAll(r.Body)
		methods = append(methods, r.URL.Path)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		f := make([]byte, 5)
		binary.BigEndian.PutUint32(f[1:5], 0)
		_, _ = w.Write(f)
		w.Header().Set("Grpc-Status", "0")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c := &achievementsClient{base: srv.URL, key: wantKey, http: srv.Client(), timeout: 5 * time.Second}
	err := c.Record(context.Background(), "0100E63013E60000", "11111111-1111-1111-1111-111111111111", []astroAchievement{
		{ID: "visit_sylva", Name: "Visit Sylva"},
	}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) != 2 || methods[0] != "/openpak.achievements.v1.Achievements/UpsertCatalogue" || methods[1] != "/openpak.achievements.v1.Achievements/Unlock" {
		t.Fatalf("methods=%v", methods)
	}
}
