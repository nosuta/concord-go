package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/nostr"
)

const apiSecret = "test-api-secret"

func newBroker(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	if cfg.LiveKitURL == "" {
		cfg.LiveKitURL = "wss://sfu.example"
	}
	if cfg.APIKey == "" {
		cfg.APIKey = "test-api-key"
	}
	if cfg.APISecret == "" {
		cfg.APISecret = apiSecret
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("new broker: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// grantFor builds a valid Authorization header for a room at ts's URL.
func grantFor(t *testing.T, sk nostr.SecretKey, ts *httptest.Server, room, method string, at nostr.Timestamp) string {
	t.Helper()
	url := ts.URL + pathPrefix + "/" + room
	ev, err := voice.GrantEvent(sk, url, method, at)
	if err != nil {
		t.Fatalf("grant event: %v", err)
	}
	return voice.AuthHeader(ev)
}

func getGrant(t *testing.T, ts *httptest.Server, room, auth string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+pathPrefix+"/"+room, nil)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestProbe(t *testing.T) {
	ts := newBroker(t, Config{})
	resp, err := http.Get(ts.URL + pathPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("probe status = %d, want 204", resp.StatusCode)
	}
}

func TestGrantMintsRoomScopedToken(t *testing.T) {
	ts := newBroker(t, Config{TokenTTL: 5 * time.Minute})
	sk := nostr.Generate()
	room := sk.Public().Hex()

	resp := getGrant(t, ts, room, grantFor(t, sk, ts, room, http.MethodGet, nostr.Timestamp(time.Now().Unix())))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	var out tokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("response json: %v (%s)", err, body)
	}
	if out.URL != "wss://sfu.example" {
		t.Fatalf("url = %q", out.URL)
	}
	if len(out.Identity) != 32 {
		t.Fatalf("identity = %q, want 32 hex chars (128 bits)", out.Identity)
	}
	if _, err := hex.DecodeString(out.Identity); err != nil {
		t.Fatalf("identity not hex: %v", err)
	}

	claims := verifyToken(t, out.Token)
	if claims["iss"] != "test-api-key" || claims["sub"] != out.Identity {
		t.Fatalf("claims = %v", claims)
	}
	video, ok := claims["video"].(map[string]any)
	if !ok || video["room"] != room || video["roomJoin"] != true {
		t.Fatalf("video claim = %v", claims["video"])
	}
	exp, nbf := int64(claims["exp"].(float64)), int64(claims["nbf"].(float64))
	if exp-nbf != 300 {
		t.Fatalf("ttl = %ds, want 300", exp-nbf)
	}
}

func TestGrantRejections(t *testing.T) {
	ts := newBroker(t, Config{})
	sk := nostr.Generate()
	room := sk.Public().Hex()
	now := nostr.Timestamp(time.Now().Unix())

	if resp := getGrant(t, ts, room, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d", resp.StatusCode)
	}
	// A grant for a different room must not authorize this one.
	other := nostr.Generate().Public().Hex()
	auth := grantFor(t, sk, ts, other, http.MethodGet, now)
	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong-room status = %d", resp.StatusCode)
	}
	// A method mismatch (signed POST, requested GET) is rejected.
	auth = grantFor(t, sk, ts, room, http.MethodPost, now)
	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong-method status = %d", resp.StatusCode)
	}
	// A stale created_at is rejected.
	auth = grantFor(t, sk, ts, room, http.MethodGet, now-120)
	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale status = %d", resp.StatusCode)
	}
	// A malformed room is a client error.
	if resp := getGrant(t, ts, "nothex", ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad-room status = %d", resp.StatusCode)
	}
}

func TestGrantReplayRejected(t *testing.T) {
	ts := newBroker(t, Config{})
	sk := nostr.Generate()
	room := sk.Public().Hex()
	auth := grantFor(t, sk, ts, room, http.MethodGet, nostr.Timestamp(time.Now().Unix()))

	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusOK {
		t.Fatalf("first status = %d", resp.StatusCode)
	}
	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replay status = %d, want 401", resp.StatusCode)
	}
}

func TestRateLimitPerIP(t *testing.T) {
	ts := newBroker(t, Config{PerIP: 2, PerRoom: 0})
	sk := nostr.Generate()
	room := sk.Public().Hex()
	now := time.Now()

	// Distinct grants (different created_at) so replay is not what trips.
	for i := 0; i < 2; i++ {
		auth := grantFor(t, sk, ts, room, http.MethodGet, nostr.Timestamp(now.Add(-time.Duration(i)*time.Second).Unix()))
		if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status = %d", i, resp.StatusCode)
		}
	}
	auth := grantFor(t, sk, ts, room, http.MethodGet, nostr.Timestamp(now.Unix()))
	if resp := getGrant(t, ts, room, auth); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third status = %d, want 429", resp.StatusCode)
	}
}

// verifyToken checks the HS256 signature and returns the decoded claims.
func verifyToken(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token parts = %d", len(parts))
	}
	mac := hmac.New(sha256.New, []byte(apiSecret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if got := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)); got != parts[2] {
		t.Fatalf("signature = %q, want %q", parts[2], got)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestClientIPTrustProxy(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.5:1234"
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")

	if got := clientIP(r, false); got != "203.0.113.5" {
		t.Fatalf("clientIP(trust=false) = %q, want the socket address", got)
	}
	if got := clientIP(r, true); got != "1.2.3.4" {
		t.Fatalf("clientIP(trust=true) = %q, want the first forwarded hop", got)
	}
}

func TestRequestURLTrustProxy(t *testing.T) {
	srv, err := New(Config{LiveKitURL: "wss://sfu", APIKey: "k", APISecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, pathPrefix+"/abc", nil)
	r.Host = "real.example"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-Forwarded-Host", "fwd.example")

	if got, want := srv.requestURL(r), "http://real.example"+pathPrefix+"/abc"; got != want {
		t.Fatalf("untrusted requestURL = %q, want %q", got, want)
	}
	srv.cfg.TrustProxy = true
	if got, want := srv.requestURL(r), "https://fwd.example"+pathPrefix+"/abc"; got != want {
		t.Fatalf("trusted requestURL = %q, want %q", got, want)
	}
	srv.cfg.PublicURL = "https://public.example"
	if got, want := srv.requestURL(r), "https://public.example"+pathPrefix+"/abc"; got != want {
		t.Fatalf("public requestURL = %q, want %q", got, want)
	}
}

// TestCORSPreflight checks that a browser can call the broker cross-origin:
// the preflight is answered and both the probe and grant responses carry the
// headers the browser requires.
func TestCORSPreflight(t *testing.T) {
	ts := newBroker(t, Config{})

	room := "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"
	req, err := http.NewRequest(http.MethodOptions, ts.URL+pathPrefix+"/"+room, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "http://localhost:55095")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "authorization")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin = %q, want *", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(got), "authorization") {
		t.Fatalf("allow-headers = %q, want to include authorization", got)
	}

	probe, err := http.Get(ts.URL + pathPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Body.Close()
	if probe.StatusCode != http.StatusNoContent {
		t.Fatalf("probe status = %d, want 204", probe.StatusCode)
	}
	if got := probe.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("probe allow-origin = %q, want *", got)
	}
}
