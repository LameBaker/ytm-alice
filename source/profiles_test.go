package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeProfile(t *testing.T, name string, auth Credentials) {
	t.Helper()
	path := profilePath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw := `{"cookie":"` + auth.Cookie + `","auth_user":"0"`
	if auth.TV != nil {
		raw += `,"tv":{"client_id":"` + auth.TV.ClientID + `","client_secret":"` + auth.TV.ClientSecret + `","refresh_token":"` + auth.TV.RefreshToken + `"}`
	}
	if err := os.WriteFile(path, []byte(raw+"}"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTVLoginIntoNamedProfileKeepsDefaultAndActive(t *testing.T) {
	t.Setenv("YTM_ALICE_DATA", t.TempDir())
	old := tvPollUnit
	tvPollUnit = time.Millisecond
	defer func() { tvPollUnit = old }()
	pages := 0
	script := tvScriptTransport(t, &pages)
	c := newCatalog()
	c.http = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/o/oauth2/device/code":
			return tvReply(200, `{"device_code":"dev-1","user_code":"ABC-DEF","verification_url":"https://www.google.com/device","expires_in":600,"interval":1}`), nil
		case "/o/oauth2/token":
			return tvReply(200, `{"access_token":"access-anna","refresh_token":"refresh-anna","expires_in":3600}`), nil
		case "/youtubei/v1/account/accounts_list":
			return jsonReply(map[string]any{"accountName": map[string]any{"simpleText": "Anna"}}), nil
		}
		return script(r)
	})}
	// Owner's default session has browser cookies; they must not reach Anna.
	writeProfile(t, defaultProfile, Credentials{Cookie: "SAPISID=owner-only"})
	before, _ := os.ReadFile(credentialPath())
	if err := c.loadAuth(); err != nil {
		t.Fatal(err)
	}
	s := &Server{catalog: c}
	out := s.authCommand(context.Background(), request{Action: "auth-tv-start", Query: "anna"})
	if out.Error != "" || out.TVLogin.Profile != "anna" {
		t.Fatalf("start: %+v", out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		out = s.authCommand(context.Background(), request{Action: "auth-tv-status"})
		if out.TVLogin.Status != "waiting" || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if out.TVLogin.Status != "done" || out.Auth != nil || len(out.Profiles) != 2 {
		t.Fatalf("status: %+v %+v %+v", out.TVLogin, out.Auth, out.Profiles)
	}
	after, _ := os.ReadFile(credentialPath())
	if string(before) != string(after) || c.activeProfile() != defaultProfile || c.credentials().Cookie != "SAPISID=owner-only" {
		t.Fatal("sign-in of another profile changed the default session")
	}
	info, err := os.Stat(profilePath("anna"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("profile not stored with 0600")
	}
	anna, err := readCredentials(profilePath("anna"))
	if err != nil || !anna.isTV() || anna.TV.RefreshToken != "refresh-anna" || anna.Cookie != "" {
		t.Fatalf("anna profile: %v %v", anna, err)
	}
	if _, err := c.startTVLogin(context.Background(), "../x"); err == nil {
		t.Fatal("profile name with a path accepted")
	}
}

func TestAuthProfileSwitchesInMemoryAndRejectsUnknown(t *testing.T) {
	t.Setenv("YTM_ALICE_DATA", t.TempDir())
	writeProfile(t, defaultProfile, Credentials{Cookie: "SAPISID=owner"})
	writeProfile(t, "anna", Credentials{Cookie: "SAPISID=anna"})
	c := newCatalog()
	if err := c.loadAuth(); err != nil {
		t.Fatal(err)
	}
	c.setAuthResult(c.credentials(), &YouTubeAccount{Name: "Owner"}, nil)
	c.cache["x"] = catalogEntry{}
	s := &Server{catalog: c}
	epoch := c.authEpoch.Load()

	out := s.command(context.Background(), request{Action: "auth-profile", Query: "nobody"})
	if out.Error == "" || c.activeProfile() != defaultProfile || c.credentials().Cookie != "SAPISID=owner" || c.authEpoch.Load() != epoch {
		t.Fatalf("unknown profile changed the session: %+v", out)
	}
	if out := s.command(context.Background(), request{Action: "auth-profile", Query: "../anna"}); out.Error == "" {
		t.Fatal("bad name accepted")
	}

	out = s.command(context.Background(), request{Action: "auth-profile", Query: "anna"})
	if out.Error != "" || out.Auth == nil || out.Auth.Profile != "anna" || c.credentials().Cookie != "SAPISID=anna" {
		t.Fatalf("switch: %+v", out)
	}
	if c.authEpoch.Load() == epoch || len(c.cache) != 0 {
		t.Fatal("switch kept the previous account's cache")
	}
	if raw, _ := os.ReadFile(credentialPath()); !strings.Contains(string(raw), "SAPISID=owner") {
		t.Fatal("switch touched the session file")
	}
	// The same profile again is free: no new epoch.
	epoch = c.authEpoch.Load()
	s.command(context.Background(), request{Action: "auth-profile", Query: "anna"})
	if c.authEpoch.Load() != epoch {
		t.Fatal("repeated hint reset the cache")
	}
	// Back to default keeps its checked account without a network call.
	s.command(context.Background(), request{Action: "auth-profile", Query: "default"})
	status := c.authStatus()
	if status.Profile != defaultProfile || !status.Valid || status.Account.Name != "Owner" {
		t.Fatalf("default status lost: %+v", status)
	}
	out = s.command(context.Background(), request{Action: "auth-status"})
	if len(out.Profiles) != 2 || out.Profiles[0].Name != defaultProfile || !out.Profiles[0].Active || out.Profiles[1].Name != "anna" || out.Profiles[1].Method != "cookies" || out.Hint == nil || out.Hint.Profile != defaultProfile {
		t.Fatalf("auth status: %+v %+v", out.Profiles, out.Hint)
	}
	// Logging out Anna while default is active leaves default alone.
	if err := c.logout("anna"); err != nil || c.credentials() == nil {
		t.Fatal("logout of another profile touched the active one")
	}
	if _, err := c.useProfile("anna"); err == nil {
		t.Fatal("removed profile still usable")
	}
}

func shortHintTimes(t *testing.T) {
	fresh, wait := profileHintFresh, profileHintWait
	profileHintFresh, profileHintWait = 8*time.Second, 150*time.Millisecond
	t.Cleanup(func() { profileHintFresh, profileHintWait = fresh, wait })
}

func profileServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("YTM_ALICE_DATA", t.TempDir())
	writeProfile(t, defaultProfile, Credentials{Cookie: "SAPISID=owner"})
	writeProfile(t, "anna", Credentials{Cookie: "SAPISID=anna"})
	c := newCatalog()
	if err := c.loadAuth(); err != nil {
		t.Fatal(err)
	}
	return &Server{catalog: c}
}

func TestVoiceProfileUsesFreshHintWithoutWaiting(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.listenAt.Store(time.Now().UnixNano())
	s.profileCommand("anna")
	start := time.Now()
	s.voiceProfile(context.Background())
	if time.Since(start) > 50*time.Millisecond || s.catalog.activeProfile() != "anna" {
		t.Fatal("fresh hint not used at once")
	}
}

func TestVoiceProfileWaitsForLateHint(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.listenAt.Store(time.Now().UnixNano())
	time.AfterFunc(40*time.Millisecond, func() { s.profileCommand("anna") })
	start := time.Now()
	s.voiceProfile(context.Background())
	if waited := time.Since(start); waited < 30*time.Millisecond || waited > 140*time.Millisecond || s.catalog.activeProfile() != "anna" {
		t.Fatalf("late hint: waited %v, profile %s", waited, s.catalog.activeProfile())
	}
}

func TestVoiceProfileFallsBackToDefault(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	// Anna spoke before; this utterance started later and has no hint.
	s.profileCommand("anna")
	s.listenAt.Store(time.Now().Add(1500 * time.Millisecond).UnixNano())
	start := time.Now()
	s.voiceProfile(context.Background())
	if waited := time.Since(start); waited < 140*time.Millisecond || s.catalog.activeProfile() != defaultProfile || s.catalog.credentials().Cookie != "SAPISID=owner" {
		t.Fatalf("no hint: waited %v, profile %s", waited, s.catalog.activeProfile())
	}
	// A hint older than the freshness window does not count either.
	profileHintFresh = 10 * time.Millisecond
	s.listenAt.Store(0)
	s.profileCommand("anna")
	time.Sleep(20 * time.Millisecond)
	s.voiceProfile(context.Background())
	if s.catalog.activeProfile() != defaultProfile {
		t.Fatal("stale hint used")
	}
}

func TestVoiceProfileUnknownSpeakerUsesDefaultAtOnce(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.profileCommand("anna")
	if out := s.profileCommand("guest"); out.Error == "" || s.catalog.activeProfile() != "anna" {
		t.Fatal("unknown profile must fail and keep the current one")
	}
	start := time.Now()
	s.voiceProfile(context.Background())
	if time.Since(start) > 50*time.Millisecond || s.catalog.activeProfile() != defaultProfile {
		t.Fatal("unknown speaker borrowed the previous account")
	}
}

// Bridge says nobody was recognised: personal music is refused after the
// wait, the account stays as it was, and the name cannot become a profile.
func TestVoiceProfileUnnamedSpeakerRefused(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.profileCommand("anna")
	s.listenAt.Store(time.Now().UnixNano())
	if out := s.profileCommand(unnamedSpeaker); out.Error != "" || s.catalog.activeProfile() != "anna" {
		t.Fatalf("unnamed hint must keep the account: %+v, %s", out, s.catalog.activeProfile())
	}
	start := time.Now()
	ctx, named := s.voiceProfile(context.Background())
	if waited := time.Since(start); named || waited < 140*time.Millisecond || ctx == nil || s.catalog.activeProfile() != "anna" {
		t.Fatalf("unnamed: named=%t waited %v profile %s", named, waited, s.catalog.activeProfile())
	}
	if validProfile(unnamedSpeaker) == nil {
		t.Fatal("a profile named like the unnamed hint must be rejected")
	}
}

// A match after «nobody recognised» within the wait still names the speaker.
func TestVoiceProfileNameAfterUnnamed(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.listenAt.Store(time.Now().UnixNano())
	s.profileCommand(unnamedSpeaker)
	time.AfterFunc(40*time.Millisecond, func() { s.profileCommand("anna") })
	if _, named := s.voiceProfile(context.Background()); !named || s.catalog.activeProfile() != "anna" {
		t.Fatalf("late name: named=%t profile %s", named, s.catalog.activeProfile())
	}
}

// An «unnamed» hint from an earlier utterance does not refuse this one.
func TestVoiceProfileStaleUnnamedFallsBack(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	s.profileCommand(unnamedSpeaker)
	s.listenAt.Store(time.Now().Add(1500 * time.Millisecond).UnixNano())
	if _, named := s.voiceProfile(context.Background()); !named || s.catalog.activeProfile() != defaultProfile {
		t.Fatalf("stale unnamed: named=%t profile %s", named, s.catalog.activeProfile())
	}
}

func TestPersonalActionsAndProfileFlag(t *testing.T) {
	for _, c := range []struct {
		action, query string
		personal      bool
	}{{"recommendations", "", true}, {"play", "мои лайки", true}, {"liked", "", true}, {"playlists", "", true}, {"playlist", "PL1", true}, {"play", "linkin park numb", false}, {"search", "мои лайки", false}, {"next", "", false}} {
		if personalAction(c.action, c.query) != c.personal {
			t.Fatalf("%s %q", c.action, c.query)
		}
	}
	if p, rest, ok := profileFlag([]string{"tv", "--profile", "anna"}); !ok || p != "anna" || len(rest) != 1 || rest[0] != "tv" {
		t.Fatal("login tv --profile anna")
	}
	if _, _, ok := profileFlag([]string{"--profile"}); ok {
		t.Fatal("--profile without a name accepted")
	}
}
