package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nosuta/concord-go/pkg/voice"
	"github.com/nosuta/nostr"
)

func TestKeygen(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"keygen"}, &out, &errb); code != 0 {
		t.Fatalf("keygen exit = %d, stderr = %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "secret:") || !strings.Contains(out.String(), "pubkey:") {
		t.Fatalf("keygen output = %q", out.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--secret", (nostr.SecretKey{3}).Hex(), "frobnicate"}, &out, &errb); code != 2 {
		t.Fatalf("unknown command exit = %d, want 2", code)
	}
}

func TestMissingSecret(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"create"}, &out, &errb); code != 2 {
		t.Fatalf("missing secret exit = %d, want 2", code)
	}
}

func TestJoinLinkRequiresLocatorAndFragment(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "store.db")
	secret := (nostr.SecretKey{3}).Hex()
	base := []string{"--offline", "--store", storePath, "--secret", secret}

	var out, errb bytes.Buffer
	code := run(append(base, "join", "--locator", "naddr1xyz"), &out, &errb)
	if code != 1 {
		t.Fatalf("join with only --locator exit = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "--fragment") {
		t.Fatalf("stderr = %q, want a --fragment hint", errb.String())
	}
}

func TestOfflineFlow(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "store.db")
	secret := (nostr.SecretKey{3}).Hex()
	base := []string{"--offline", "--store", storePath, "--secret", secret}

	runOK := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := run(append(append([]string(nil), base...), args...), &out, &errb); code != 0 {
			t.Fatalf("%v exit = %d, stderr = %s", args, code, errb.String())
		}
		return out.String()
	}

	communityID := strings.TrimSpace(runOK("create"))
	if len(communityID) != 64 {
		t.Fatalf("community id = %q", communityID)
	}

	channelID := strings.TrimSpace(runOK("channel-create", "--community", communityID, "--name", "general"))
	if len(channelID) != 64 {
		t.Fatalf("channel id = %q", channelID)
	}

	channels := runOK("channels", "--community", communityID)
	if !strings.Contains(channels, channelID) || !strings.Contains(channels, "general") {
		t.Fatalf("channels output = %q", channels)
	}

	// A private channel can be renamed and flipped public, then deleted.
	secretID := strings.TrimSpace(runOK("channel-create", "--community", communityID, "--name", "secret", "--private"))
	// Rotating its key is what revokes a leaked invite's read access; the sign
	// and delivery are offline no-ops here, but the epoch must advance.
	rekeyed := runOK("channel-rekey", "--community", communityID, "--channel", secretID)
	if !strings.Contains(rekeyed, "epoch: ") {
		t.Fatalf("channel-rekey output = %q", rekeyed)
	}
	runOK("channel-update", "--community", communityID, "--channel", secretID, "--public", "--name", "renamed")
	updated := runOK("channels", "--community", communityID)
	if !strings.Contains(updated, "renamed") || !strings.Contains(updated, "public") {
		t.Fatalf("channels after update = %q", updated)
	}
	runOK("channel-delete", "--community", communityID, "--channel", secretID)

	// The channel key survives a fresh process (new store handle).
	runOK("send", "--community", communityID, "--channel", channelID, "--text", "hello")
	history := runOK("history", "--community", communityID, "--channel", channelID)
	if !strings.Contains(history, "hello") {
		t.Fatalf("history output = %q, want the sent message", history)
	}
	runOK("metadata", "--community", communityID, "--name", "General", "--timer", "60")

	// listen catches up before streaming and exits offline (no live relays).
	// The default pass is state-only; --all-channels takes the explicit full
	// pass. Both must parse and succeed.
	runOK("listen", "--community", communityID)
	runOK("listen", "--community", communityID, "--all-channels")

	refoundOut := runOK("refound", "--community", communityID)
	if !strings.Contains(refoundOut, "epoch: 1") {
		t.Fatalf("refound output = %q", refoundOut)
	}

	roleID := strings.TrimSpace(runOK("role-create", "--community", communityID, "--name", "moderator", "--perm", "kick", "--perm", "ban"))
	if len(roleID) != 64 {
		t.Fatalf("role id = %q", roleID)
	}
	roles := runOK("roles", "--community", communityID)
	if !strings.Contains(roles, roleID) || !strings.Contains(roles, "moderator") {
		t.Fatalf("roles output = %q", roles)
	}

	member := (nostr.SecretKey{9}).Public().Hex()
	runOK("grant", "--community", communityID, "--member", member, "--role", roleID)
	runOK("grant", "--community", communityID, "--member", member)
	runOK("ban", "--community", communityID, "--member", member)
	runOK("kick", "--community", communityID, "--member", member)

	communities := runOK("communities")
	if !strings.Contains(communities, communityID) {
		t.Fatalf("communities output = %q", communities)
	}

	inviteOut := runOK("invite", "--community", communityID, "--base", "https://app.example")
	if !strings.Contains(inviteOut, "locator: naddr1") {
		t.Fatalf("invite lacks an naddr locator: %q", inviteOut)
	}
	if !strings.Contains(inviteOut, "link: https://app.example/invite/naddr1") {
		t.Fatalf("invite lacks a shareable link: %q", inviteOut)
	}
	signer := fieldValue(inviteOut, "signer: ")
	if len(signer) != 64 {
		t.Fatalf("invite lacks a signer pubkey: %q", inviteOut)
	}

	// The minted link is persisted, so a later process can list it, refresh it
	// in place, and revoke it without the signer secret ever leaving the store.
	listed := runOK("invite", "--community", communityID, "--list")
	if !strings.Contains(listed, signer) || !strings.Contains(listed, "epoch=1") {
		t.Fatalf("invite --list = %q, want the minted link", listed)
	}
	refreshed := runOK("invite", "--community", communityID, "--refresh", signer)
	if !strings.Contains(refreshed, "epoch: 1") {
		t.Fatalf("invite --refresh = %q", refreshed)
	}

	// An expired link stops accepting joins but stays in the Registry, so
	// --prune is what retires it locally and clears the stale Public state.
	expiredOut := runOK("invite", "--community", communityID, "--expires", "1000")
	expiredSigner := fieldValue(expiredOut, "signer: ")
	pruned := runOK("invite", "--community", communityID, "--prune")
	if !strings.Contains(pruned, "pruned: "+expiredSigner) {
		t.Fatalf("invite --prune = %q, want the expired signer", pruned)
	}
	if listed = runOK("invite", "--community", communityID, "--list"); strings.Contains(listed, expiredSigner) {
		t.Fatalf("pruned link still listed: %q", listed)
	}
	if !strings.Contains(listed, signer) {
		t.Fatalf("prune dropped the live link: %q", listed)
	}
	if again := runOK("invite", "--community", communityID, "--prune"); !strings.Contains(again, "no expired links") {
		t.Fatalf("second invite --prune = %q", again)
	}

	runOK("invite", "--community", communityID, "--revoke", signer)
	if listed = runOK("invite", "--community", communityID, "--list"); strings.Contains(listed, signer) {
		t.Fatalf("revoked link still listed: %q", listed)
	}

	// Dissolution is terminal; run it last.
	if out := runOK("dissolve", "--community", communityID); !strings.Contains(out, "dissolved") {
		t.Fatalf("dissolve output = %q", out)
	}
}

// fieldValue returns the text after prefix on the first matching line.
func fieldValue(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func TestDiscoverOfflineRequiresRelays(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "store.db")
	secret := (nostr.SecretKey{3}).Hex()
	base := []string{"--offline", "--store", storePath, "--secret", secret}

	var out, errb bytes.Buffer
	code := run(append(base, "discover"), &out, &errb)
	if code != 1 {
		t.Fatalf("discover offline exit = %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "discover needs relays") {
		t.Fatalf("stderr = %q, want a relay hint", errb.String())
	}
}

func TestCallOffline(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "store.db")
	secret := (nostr.SecretKey{3}).Hex()
	base := []string{"--offline", "--store", storePath, "--secret", secret}

	runOK := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := run(append(append([]string(nil), base...), args...), &out, &errb); code != 0 {
			t.Fatalf("%v exit = %d, stderr = %s", args, code, errb.String())
		}
		return out.String()
	}

	communityID := strings.TrimSpace(runOK("create"))
	channelID := strings.TrimSpace(runOK("channel-create", "--community", communityID, "--name", "voice"))

	status := runOK("call", "status", "--community", communityID, "--channel", channelID, "--watch", "0s")
	if !strings.Contains(status, "room: ") || !strings.Contains(status, "participants: (none)") {
		t.Fatalf("call status output = %q", status)
	}

	if out := runOK("call", "leave", "--community", communityID, "--channel", channelID); !strings.Contains(out, "left") {
		t.Fatalf("call leave output = %q", out)
	}

	// join without a broker is a usage error.
	var out, errb bytes.Buffer
	code := run(append(append([]string(nil), base...), "call", "join", "--community", communityID, "--channel", channelID), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "--broker") {
		t.Fatalf("call join without broker exit = %d, stderr = %q", code, errb.String())
	}
}

func TestCallTokenAgainstBroker(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/concord/av" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		room := strings.TrimPrefix(r.URL.Path, "/.well-known/concord/av/")
		ev, err := voice.ParseAuthHeader(r.Header.Get("Authorization"))
		if err != nil {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		url := "http://" + r.Host + r.URL.Path
		if err := voice.VerifyGrant(ev, room, url, http.MethodGet, nostr.Timestamp(time.Now().Unix())); err != nil {
			http.Error(w, "bad grant", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":    "test-jwt",
			"url":      "wss://sfu.example",
			"identity": "deadbeefdeadbeef",
		})
	}))
	defer broker.Close()

	storePath := filepath.Join(t.TempDir(), "store.db")
	secret := (nostr.SecretKey{3}).Hex()
	base := []string{"--offline", "--store", storePath, "--secret", secret}
	runOK := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := run(append(append([]string(nil), base...), args...), &out, &errb); code != 0 {
			t.Fatalf("%v exit = %d, stderr = %s", args, code, errb.String())
		}
		return out.String()
	}
	communityID := strings.TrimSpace(runOK("create"))
	channelID := strings.TrimSpace(runOK("channel-create", "--community", communityID, "--name", "voice"))

	out := runOK("call", "token", "--community", communityID, "--channel", channelID, "--broker", broker.URL)
	for _, want := range []string{"token: test-jwt", "url: wss://sfu.example", "identity: deadbeefdeadbeef"} {
		if !strings.Contains(out, want) {
			t.Fatalf("call token output = %q, want %q", out, want)
		}
	}
}
