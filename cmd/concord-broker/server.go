// Package main implements concord-broker: the blind CORD-07 token broker.
// It mints short-lived SFU tokens to anyone who proves possession of a
// Channel's voice_key by signing a NIP-98-style grant (CORD-07 §2). It holds
// no community secrets, learns no membership, and keeps no state beyond a
// transient anti-replay set and rate-limit counters.
package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/nostr"
)

const (
	// ReplayRetention is how long a used grant id is remembered; the spec
	// requires at least 240s, twice the ±60s freshness window.
	ReplayRetention = 240 * time.Second
	// pathPrefix is the broker's well-known location.
	pathPrefix = "/.well-known/concord/av"
)

// Config configures the broker. LiveKitURL, APIKey, and APISecret are
// required.
type Config struct {
	// LiveKitURL is the SFU websocket URL returned to clients.
	LiveKitURL string
	// APIKey and APISecret sign the minted JWT (HS256).
	APIKey    string
	APISecret string
	// TokenTTL is the minted token's lifetime.
	TokenTTL time.Duration
	// PublicURL is this broker's canonical base URL (scheme + host, no path),
	// used to reconstruct the exact `u` tag the client signed. When empty the
	// request's own scheme/host is used.
	PublicURL string
	// TrustProxy makes the broker honor X-Forwarded-Proto/Host/For headers.
	// Leave it false when directly exposed: those headers are client-controlled
	// and would let a caller spoof its IP past the rate limiter.
	TrustProxy bool
	// PerIP and PerRoom cap requests per Window. Zero disables the limit.
	PerIP   int
	PerRoom int
	Window  time.Duration
	// Now is the clock, injectable for tests. Nil uses time.Now.
	Now func() time.Time
}

// Server is the broker's HTTP handler and transient state.
type Server struct {
	cfg      Config
	replay   *replaySet
	limiters *limiters
}

// New validates cfg and builds a broker.
func New(cfg Config) (*Server, error) {
	if cfg.LiveKitURL == "" || cfg.APIKey == "" || cfg.APISecret == "" {
		return nil, errors.New("broker: livekit-url, api-key, and api-secret are required")
	}
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = 10 * time.Minute
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Server{
		cfg:      cfg,
		replay:   newReplaySet(),
		limiters: newLimiters(),
	}, nil
}

// Handler returns the broker's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathPrefix, s.handleProbe)
	mux.HandleFunc("GET "+pathPrefix+"/{room}", s.handleGrant)
	return withCORS(mux)
}

// withCORS lets browser frontends call the broker from another origin (e.g. a
// web GUI or a localhost dev server). The grant is a bearer credential the
// caller already holds and requests carry no cookies, so a wildcard origin
// grants no ambient authority; the Authorization header is what the browser
// preflights, hence the explicit allow.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, pathPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization")
		h.Set("Access-Control-Max-Age", "600")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleProbe answers the capability probe with 204 No Content.
func (s *Server) handleProbe(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

type tokenResponse struct {
	Token    string `json:"token"`
	URL      string `json:"url"`
	Identity string `json:"identity"`
}

// handleGrant verifies a signed grant and mints a room-scoped token under a
// fresh SFU identity.
func (s *Server) handleGrant(w http.ResponseWriter, r *http.Request) {
	now := s.cfg.Now()
	clientIP := clientIP(r, s.cfg.TrustProxy)
	room := r.PathValue("room")
	if _, err := nostr.PubKeyFromHex(room); err != nil || room != strings.ToLower(room) {
		http.Error(w, "invalid room", http.StatusBadRequest)
		return
	}
	if !s.limiters.allow("ip:"+clientIP, s.cfg.PerIP, s.cfg.Window, now) ||
		!s.limiters.allow("room:"+room, s.cfg.PerRoom, s.cfg.Window, now) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}

	ev, err := voice.ParseAuthHeader(r.Header.Get("Authorization"))
	if err != nil {
		http.Error(w, "invalid authorization header", http.StatusUnauthorized)
		return
	}
	requestURL := s.requestURL(r)
	if err := voice.VerifyGrant(ev, room, requestURL, http.MethodGet, nostr.Timestamp(now.Unix())); err != nil {
		http.Error(w, "grant rejected", http.StatusUnauthorized)
		return
	}
	if !s.replay.firstUse(ev.ID, now, ReplayRetention) {
		http.Error(w, "grant already used", http.StatusUnauthorized)
		return
	}

	identity, err := randomIdentity()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := mintToken(s.cfg.APIKey, s.cfg.APISecret, identity, room, s.cfg.TokenTTL, now)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(tokenResponse{
		Token:    token,
		URL:      s.cfg.LiveKitURL,
		Identity: identity,
	})
}

// requestURL reconstructs the canonical URL the client signed into its `u`
// tag. A configured PublicURL wins; otherwise the request's own scheme/host
// is used, honoring the proxy's X-Forwarded-* headers.
func (s *Server) requestURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return strings.TrimSuffix(s.cfg.PublicURL, "/") + r.URL.Path
	}
	scheme := ""
	host := ""
	if s.cfg.TrustProxy {
		scheme = r.Header.Get("X-Forwarded-Proto")
		host = r.Header.Get("X-Forwarded-Host")
	}
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host + r.URL.Path
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			if first, _, ok := strings.Cut(fwd, ","); ok {
				return strings.TrimSpace(first)
			}
			return strings.TrimSpace(fwd)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// randomIdentity mints a 128-bit SFU identity, hex-encoded. The entropy
// feeds the per-sender key derivation, so it MUST NOT be predictable.
func randomIdentity() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// mintToken builds a LiveKit-compatible HS256 JWT scoped to one room.
func mintToken(apiKey, apiSecret, identity, room string, ttl time.Duration, now time.Time) (string, error) {
	header := map[string]string{"alg": "HS256", "typ": "JWT"}
	claims := map[string]any{
		"iss": apiKey,
		"sub": identity,
		"nbf": now.Unix(),
		"exp": now.Add(ttl).Unix(),
		"video": map[string]any{
			"room":     room,
			"roomJoin": true,
		},
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(claimsJSON)
	mac := hmac.New(sha256.New, []byte(apiSecret))
	mac.Write([]byte(signing))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signing + "." + sig, nil
}

// replaySet remembers grant ids that have been used.
type replaySet struct {
	mu   sync.Mutex
	seen map[nostr.ID]time.Time
}

func newReplaySet() *replaySet {
	return &replaySet{seen: map[nostr.ID]time.Time{}}
}

// firstUse records id and reports whether it is new. Used ids are dropped
// after retention.
func (r *replaySet) firstUse(id nostr.ID, now time.Time, retention time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for seenID, at := range r.seen {
		if now.Sub(at) > retention {
			delete(r.seen, seenID)
		}
	}
	if _, ok := r.seen[id]; ok {
		return false
	}
	r.seen[id] = now
	return true
}

// limiters is a fixed-window counter keyed by an arbitrary string.
type limiters struct {
	mu       sync.Mutex
	counters map[string]*window
}

type window struct {
	count int
	reset time.Time
}

func newLimiters() *limiters {
	return &limiters{counters: map[string]*window{}}
}

// allow reports whether key is within limit requests for the current window.
// A non-positive limit disables the check.
func (l *limiters) allow(key string, limit int, size time.Duration, now time.Time) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.counters) > maxLimiterKeys {
		for k, w := range l.counters {
			if now.After(w.reset) {
				delete(l.counters, k)
			}
		}
	}
	w, ok := l.counters[key]
	if !ok || now.After(w.reset) {
		l.counters[key] = &window{count: 1, reset: now.Add(size)}
		return true
	}
	w.count++
	return w.count <= limit
}

// maxLimiterKeys bounds the limiter map so spoofed keys cannot exhaust memory.
const maxLimiterKeys = 1 << 16
