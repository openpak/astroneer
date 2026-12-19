package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type userDataRecord struct {
	Value       string `json:"Value"`
	LastUpdated string `json:"LastUpdated"`
	Permission  string `json:"Permission"`
}

type playerRecord struct {
	AccountID   string                    `json:"account_id,omitempty"`
	DisplayName string                    `json:"display_name,omitempty"`
	DataVersion uint32                    `json:"data_version"`
	Data        map[string]userDataRecord `json:"data,omitempty"`
}

type userDataStore struct {
	mu      sync.RWMutex
	path    string
	players map[string]*playerRecord // keyed by PlayFabId
}

func newUserDataStore(stateDir string) *userDataStore {
	s := &userDataStore{
		players: make(map[string]*playerRecord),
	}
	if stateDir != "" {
		s.path = filepath.Join(stateDir, "userdata.json")
		s.load()
	}
	return s
}

func (s *userDataStore) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[astroneer] userdata load error: %v", err)
		}
		return
	}
	var m map[string]*playerRecord
	if err := json.Unmarshal(raw, &m); err != nil {
		log.Printf("[astroneer] userdata parse error: %v", err)
		return
	}
	if m != nil {
		s.players = m
	}
}

func (s *userDataStore) saveLocked() {
	if s.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		log.Printf("[astroneer] userdata mkdir error: %v", err)
		return
	}
	raw, err := json.Marshal(s.players)
	if err != nil {
		log.Printf("[astroneer] userdata marshal error: %v", err)
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("[astroneer] userdata write error: %v", err)
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		log.Printf("[astroneer] userdata rename error: %v", err)
	}
}

func (s *userDataStore) ensureLocked(pid, accountID string) *playerRecord {
	p, ok := s.players[pid]
	if !ok {
		p = &playerRecord{
			AccountID: accountID,
			Data:      make(map[string]userDataRecord),
		}
		s.players[pid] = p
	}
	if accountID != "" && p.AccountID == "" {
		p.AccountID = accountID
	}
	if p.Data == nil {
		p.Data = make(map[string]userDataRecord)
	}
	return p
}

func (s *userDataStore) get(pid string, keys []string) (map[string]userDataRecord, uint32) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.players[pid]
	if !ok {
		return map[string]userDataRecord{}, 0
	}
	out := make(map[string]userDataRecord, len(p.Data))
	if len(keys) == 0 {
		for k, v := range p.Data {
			out[k] = v
		}
		return out, p.DataVersion
	}
	for _, k := range keys {
		if v, exists := p.Data[k]; exists {
			out[k] = v
		}
	}
	return out, p.DataVersion
}

func (s *userDataStore) update(pid, accountID string, data map[string]*string, keysToRemove []string, permission string, now time.Time) uint32 {
	if permission == "" {
		permission = "Private"
	}
	ts := now.UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.ensureLocked(pid, accountID)
	for k, v := range data {
		if len(k) == 0 || len(k) > 128 {
			continue
		}
		if v == nil {
			delete(p.Data, k)
			continue
		}
		p.Data[k] = userDataRecord{
			Value:       *v,
			LastUpdated: ts,
			Permission:  permission,
		}
	}
	for _, k := range keysToRemove {
		delete(p.Data, k)
	}
	p.DataVersion++
	s.saveLocked()
	return p.DataVersion
}

func (s *userDataStore) setDisplayName(pid, accountID, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.ensureLocked(pid, accountID)
	if p.DisplayName == name {
		return
	}
	p.DisplayName = name
	s.saveLocked()
}

func (s *userDataStore) getDisplayName(pid string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p, ok := s.players[pid]; ok {
		return p.DisplayName
	}
	return ""
}

func (s *userDataStore) eraseAccount(accountID string) int {
	if accountID == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	for pid, p := range s.players {
		if p.AccountID == accountID {
			delete(s.players, pid)
			removed++
		}
	}
	if removed > 0 {
		s.saveLocked()
	}
	return removed
}
