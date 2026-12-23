package web

import (
	"sort"
	"strings"
	"sync"
	"time"
)

const presenceTTL = 90 * time.Second

const maxPresence = 20000

const maxTabsPerListener = 8

const presenceSweepInterval = 5 * time.Second

type Listener struct {
	ID        string `json:"id"`
	IP        string `json:"ip"`
	UserAgent string `json:"userAgent"`
	Mode      string `json:"mode"`
	JoinedAt  int64  `json:"joinedAt"`
	LastSeen  int64  `json:"lastSeen"`
}

type Presence struct {
	mu          sync.Mutex
	byKey       map[string]*Listener
	revoked     map[string]int64
	blockedIPs  map[string]int64
	lastCleanup int64
}

func NewPresence() *Presence {
	return &Presence{
		byKey:      make(map[string]*Listener),
		revoked:    make(map[string]int64),
		blockedIPs: make(map[string]int64),
	}
}

func presenceKey(hash, tabID string) string {
	if tabID == "" {
		tabID = "default"
	}
	return hash + ":" + tabID
}

func listenerID(hash, tabID string) string {
	hashPart := hash
	if len(hashPart) > 8 {
		hashPart = hashPart[:8]
	}
	tabPart := tabID
	if len(tabPart) > 10 {
		tabPart = tabPart[:10]
	}
	if tabPart == "" {
		tabPart = "default"
	}
	return hashPart + "-" + tabPart
}

func (p *Presence) Touch(hash, tabID, ip, userAgent, mode string, now time.Time) Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanupLocked(now)
	key := presenceKey(hash, tabID)
	listener, ok := p.byKey[key]
	if !ok {
		if len(p.byKey) >= maxPresence || p.tabCountLocked(hash) >= maxTabsPerListener {
			return Listener{ID: listenerID(hash, tabID), IP: ip, UserAgent: userAgent, Mode: mode, JoinedAt: now.UnixMilli(), LastSeen: now.UnixMilli()}
		}
		listener = &Listener{ID: listenerID(hash, tabID), JoinedAt: now.UnixMilli()}
		p.byKey[key] = listener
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
	return len(p.byKey)
}

func (p *Presence) List(now time.Time) []Listener {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleanupLocked(now)
	out := make([]Listener, 0, len(p.byKey))
	for _, listener := range p.byKey {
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

func (p *Presence) tabCountLocked(hash string) int {
	prefix := hash + ":"
	count := 0
	for key := range p.byKey {
		if strings.HasPrefix(key, prefix) {
			count++
		}
	}
	return count
}

func (p *Presence) Leave(hash, tabID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := presenceKey(hash, tabID)
	if _, ok := p.byKey[key]; !ok {
		return false
	}
	delete(p.byKey, key)
	return true
}

func (p *Presence) Disconnect(id string, now time.Time) (string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, listener := range p.byKey {
		if listener.ID != id {
			continue
		}
		hash, _, _ := strings.Cut(key, ":")
		prefix := hash + ":"
		ip := listener.IP
		for otherKey, other := range p.byKey {
			if strings.HasPrefix(otherKey, prefix) {
				delete(p.byKey, otherKey)
				p.revoked[otherKey] = now.Add(24 * time.Hour).UnixMilli()
				if ip == "" {
					ip = other.IP
				}
			}
		}
		return hash, ip, true
	}
	return "", "", false
}

func (p *Presence) BlockIP(ip string, now time.Time, duration time.Duration) {
	if ip == "" {
		return
	}
	p.mu.Lock()
	p.blockedIPs[ip] = now.Add(duration).UnixMilli()
	p.mu.Unlock()
}

func (p *Presence) IPBlocked(ip string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	expires, ok := p.blockedIPs[ip]
	if !ok {
		return false
	}
	if expires <= now.UnixMilli() {
		delete(p.blockedIPs, ip)
		return false
	}
	return true
}

func (p *Presence) Revoked(hash, tabID string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := presenceKey(hash, tabID)
	expires, ok := p.revoked[key]
	if !ok {
		return false
	}
	if expires <= now.UnixMilli() {
		delete(p.revoked, key)
		return false
	}
	return true
}

func (p *Presence) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byKey = make(map[string]*Listener)
}

func (p *Presence) cleanupLocked(now time.Time) {
	nowMS := now.UnixMilli()
	if nowMS-p.lastCleanup < presenceSweepInterval.Milliseconds() {
		return
	}
	p.lastCleanup = nowMS
	cutoff := now.Add(-presenceTTL).UnixMilli()
	for key, listener := range p.byKey {
		if listener.LastSeen < cutoff {
			delete(p.byKey, key)
		}
	}
	for key, expires := range p.revoked {
		if expires <= now.UnixMilli() {
			delete(p.revoked, key)
		}
	}
	for ip, expires := range p.blockedIPs {
		if expires <= now.UnixMilli() {
			delete(p.blockedIPs, ip)
		}
	}
}
