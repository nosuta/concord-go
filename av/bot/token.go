package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nosuta/nostr"

	"github.com/nosuta/concord-go/pkg/voice"
)

// Token is a broker response (CORD-07 §2).
type Token struct {
	Token    string `json:"token"`
	URL      string `json:"url"`
	Identity string `json:"identity"`
}

// FetchToken proves possession of voice_key.sk with a NIP-98 grant and asks
// the broker for a room token.
func FetchToken(ctx context.Context, brokerOrigin, room string, sk nostr.SecretKey) (Token, error) {
	origin, err := voice.Origin(brokerOrigin)
	if err != nil {
		return Token{}, err
	}
	url := origin + "/.well-known/concord/av/" + room
	ev, err := voice.GrantEvent(sk, url, http.MethodGet, nostr.Timestamp(time.Now().Unix()))
	if err != nil {
		return Token{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Authorization", voice.AuthHeader(ev))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Token{}, fmt.Errorf("bot: broker returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out Token
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Token{}, err
	}
	if out.Token == "" || out.Identity == "" {
		return Token{}, errors.New("bot: broker response missing token or identity")
	}
	return out, nil
}

// Probe checks the broker capability endpoint (204).
func Probe(ctx context.Context, brokerOrigin string) error {
	origin, err := voice.Origin(brokerOrigin)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/.well-known/concord/av", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("bot: broker probe returned %d", resp.StatusCode)
	}
	return nil
}
