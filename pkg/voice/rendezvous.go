package voice

import (
	"crypto/sha256"
	"errors"
	"net"
	"net/url"
	"sort"
	"strings"
)

// ErrOrigin reports a broker URL that has no usable RFC 6454 origin.
var ErrOrigin = errors.New("voice: invalid broker origin")

// Origin returns the RFC 6454 ASCII serialization of a broker URL: lowercase
// scheme and host, default port omitted, no userinfo, no path, and no
// trailing slash (CORD-07 §5). Two clients MUST hash one canonical byte-form,
// or the rendezvous tie-break never settles.
func Origin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrOrigin
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", ErrOrigin
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrOrigin
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", ErrOrigin
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		// Re-bracket a bare IPv6 literal after Hostname stripped it.
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}

// roomHash is sha256(voice_room[32] || utf8(origin)).
func roomHash(room [32]byte, origin string) [32]byte {
	h := sha256.New()
	h.Write(room[:])
	h.Write([]byte(origin))
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// TieBreak picks the origin with the smallest sha256(voice_room || origin),
// the deterministic convergence order of CORD-07 §5. Equal hashes (a
// cryptographic impossibility worth handling anyway) break on the origin
// bytes. It returns an error for an empty set.
func TieBreak(room [32]byte, origins []string) (string, error) {
	uniq := canonicalSet(origins)
	if len(uniq) == 0 {
		return "", ErrOrigin
	}
	best := uniq[0]
	bestHash := roomHash(room, best)
	for _, origin := range uniq[1:] {
		h := roomHash(room, origin)
		if cmpHash(h, bestHash) < 0 {
			best, bestHash = origin, h
		}
	}
	return best, nil
}

// Convergence is the pure rendezvous decision: which broker to connect to
// and whether that means leaving the caller's own.
type Convergence struct {
	// Target is the canonical origin to join.
	Target string
	// Migrate is true when Target differs from the caller's own origin, i.e.
	// a split heals by moving to the winner (CORD-07 §5).
	Migrate bool
}

// Decide resolves the broker to converge on given the caller's own origin
// and the origins of live joined presence. With no other participants it
// keeps ownOrigin; when anyone is present it joins their broker, applying the
// tie-break over the present origins only (CORD-07 §5) — own preference never
// overrides an occupied room, so a split heals deterministically.
func Decide(room [32]byte, ownOrigin string, others []string) (Convergence, error) {
	own, err := Origin(ownOrigin)
	if err != nil {
		return Convergence{}, err
	}
	live := canonicalSet(others)
	if len(live) == 0 {
		return Convergence{Target: own}, nil
	}
	target, err := TieBreak(room, live)
	if err != nil {
		return Convergence{}, err
	}
	return Convergence{Target: target, Migrate: target != own}, nil
}

// canonicalSet canonicalizes, drops empties, dedups, and sorts origins so
// tie evaluation is independent of input order.
func canonicalSet(origins []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range origins {
		origin, err := Origin(raw)
		if err != nil {
			continue
		}
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		out = append(out, origin)
	}
	sort.Strings(out)
	return out
}

func cmpHash(a, b [32]byte) int {
	for i := 0; i < 32; i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}
