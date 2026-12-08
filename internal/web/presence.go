package web

import (
	"sort"
	"sync"
	"time"
)

const presenceTTL = 30 * time.Second

type Listener struct {
	ID        string `json:"id"`
	IP        string `json:"ip"`
	UserAgent string `json:"userAgent"`
	Mode      string `json:"mode"`
	JoinedAt  int64  `json:"joinedAt"`
	LastSeen  int64  `json:"lastSeen"`
}

type Presence struct {
	mu      sync.Mutex
	byHash  map[string]*Listener
	revoked map[string]int64
}

func NewPresence() *Presence {
	return &Presence{
		byHash:  make(map[string]*Listener),
		revoked: make(map[string]int64),
	}
}

func (p *Presence) Touch(hash, ip, userAgent, mode string, now time.Time) Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanupLocked(now)
	listener, ok := p.byHash[hash]
	if !ok {
		id := hash
		if len(id) > 12 {
			id = id[:12]
		}
		listener = &Listener{ID: id, JoinedAt: now.UnixMilli()}
		p.byHash[hash] = listener
	}
	listener.IP = ip
	listener.UserAgent = userAgent
	listener.Mode = mode
	listener.LastSeen = now.UnixMilli()
	return *listener
}

func (p *Presence) Count(now time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanupLocked(now)
	return len(p.byHash)
}

func (p *Presence) List(now time.Time) []Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanupLocked(now)
	out := make([]Listener, 0, len(p.byHash))
	for _, listener := range p.byHash {
		out = append(out, *listener)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].JoinedAt == out[j].JoinedAt {
			return out[i].ID < out[j].ID
		}
		return out[i].JoinedAt < out[j].JoinedAt
	})
	return out
}

func (p *Presence) Disconnect(id string, now time.Time) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for hash, listener := range p.byHash {
		if listener.ID == id {
			delete(p.byHash, hash)
			p.revoked[hash] = now.Add(24 * time.Hour).UnixMilli()
			return hash, true
		}
	}
	return "", false
}

func (p *Presence) Revoked(hash string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	expires, ok := p.revoked[hash]
	if !ok {
		return false
	}
	if expires <= now.UnixMilli() {
		delete(p.revoked, hash)
		return false
	}
	return true
}

func (p *Presence) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byHash = make(map[string]*Listener)
}

func (p *Presence) cleanupLocked(now time.Time) {
	cutoff := now.Add(-presenceTTL).UnixMilli()
	for hash, listener := range p.byHash {
		if listener.LastSeen < cutoff {
			delete(p.byHash, hash)
		}
	}
	for hash, expires := range p.revoked {
		if expires <= now.UnixMilli() {
			delete(p.revoked, hash)
		}
	}
}
