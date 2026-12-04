package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const musicOrigin = "https://music.youtube.com"

// Credentials travel in SSH stdin, the root-only socket, or the trusted local HTTP panel.
// They are never part of State, response, player arguments, or the package.
type Credentials struct {
	Cookie   string `json:"cookie"`
	AuthUser string `json:"auth_user"`
	PageID   string `json:"page_id,omitempty"`
	// TV is a sign-in through the YouTube TV app. Cookie is then optional and
	// only plays tracks that YouTube serves after sign-in (18+).
	TV *TVToken `json:"tv,omitempty"`
}

func (Credentials) String() string   { return "<YouTube Music session>" }
func (Credentials) GoString() string { return "<YouTube Music session>" }

type AuthStatus struct {
	Configured bool            `json:"configured"`
	Checked    bool            `json:"checked"`
	Valid      bool            `json:"valid"`
	Expired    bool            `json:"expired,omitempty"`
	Method     string          `json:"method,omitempty"`  // cookies or tv
	Cookies    bool            `json:"cookies,omitempty"` // a TV sign-in also has cookies for 18+
	Account    *YouTubeAccount `json:"account,omitempty"`
	Profile    string          `json:"profile,omitempty"` // active named sign-in, see profiles.go
}

func credentialPath() string { return filepath.Join(dataDir(), "youtube-session.json") }

func (a Credentials) sapisid() string {
	req := &http.Request{Header: http.Header{"Cookie": {a.Cookie}}}
	var fallback string
	for _, cookie := range req.Cookies() {
		if cookie.Name == "__Secure-3PAPISID" {
			return cookie.Value
		}
		if cookie.Name == "SAPISID" {
			fallback = cookie.Value
		}
	}
	return fallback
}

func (a *Credentials) isTV() bool { return a != nil && a.TV != nil }

// cookieSession is the browser part of the credentials, or nil without cookies.
func (a *Credentials) cookieSession() *Credentials {
	if a == nil || a.Cookie == "" {
		return nil
	}
	return &Credentials{Cookie: a.Cookie, AuthUser: a.AuthUser, PageID: a.PageID}
}

func (a *Credentials) validate() error {
	if a.isTV() {
		if err := a.TV.validate(); err != nil {
			return err
		}
		if a.Cookie == "" {
			if (a.AuthUser != "" && a.AuthUser != "0") || a.PageID != "" {
				return errors.New("профиль YouTube выбирается только для cookies")
			}
			a.AuthUser = "0"
			return nil
		}
		session := a.cookieSession()
		if err := session.validate(); err != nil {
			return err
		}
		a.AuthUser = session.AuthUser
		return nil
	}
	if a == nil || len(a.Cookie) == 0 || len(a.Cookie) > 48000 {
		return errors.New("нужна сессия YouTube Music до 48 КБ")
	}
	for _, ch := range a.Cookie {
		if ch < 32 || ch == 127 {
			return errors.New("некорректный Cookie: управляющие символы")
		}
	}
	if a.AuthUser == "" {
		a.AuthUser = "0"
	}
	i, err := strconv.Atoi(a.AuthUser)
	if err != nil || i < 0 || i > 99 {
		return errors.New("номер Google-аккаунта должен быть от 0 до 99")
	}
	if !validPageID(a.PageID) {
		return errors.New("некорректный профиль YouTube")
	}
	if a.sapisid() == "" {
		return errors.New("в сессии нет SAPISID; войдите в YouTube Music в браузере")
	}
	return nil
}

func (a Credentials) apply(req *http.Request, now time.Time) {
	// Do not attach credentials to video resolvers, redirects, or CDN requests.
	if a.Cookie == "" || req.URL.Scheme != "https" || req.URL.Host != "music.youtube.com" {
		return
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	sum := sha1.Sum([]byte(stamp + " " + a.sapisid() + " " + musicOrigin))
	req.Header.Set("Cookie", a.Cookie)
	req.Header.Set("Authorization", "SAPISIDHASH "+stamp+"_"+hex.EncodeToString(sum[:]))
	req.Header.Set("X-Goog-AuthUser", a.AuthUser)
	req.Header.Set("X-Origin", musicOrigin)
	if a.PageID != "" {
		req.Header.Set("X-Goog-PageId", a.PageID)
	}
}

func (c *Catalog) credentials() *Credentials {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	if c.auth == nil {
		return nil
	}
	copy := *c.auth
	return &copy
}

// loadAuth reads the session of the active profile (default after start).
func (c *Catalog) loadAuth() error {
	auth, err := readCredentials(profilePath(c.activeProfile()))
	if err != nil || auth == nil {
		return err
	}
	c.authMu.Lock()
	c.auth = auth
	c.authMu.Unlock()
	return nil
}

func (c *Catalog) checkAuth(ctx context.Context, auth *Credentials) error {
	account, err := c.accountInfo(ctx, auth)
	c.setAuthResult(auth, account, err)
	return err
}

// replaceAuth replaces the session of the active profile.
func (c *Catalog) replaceAuth(ctx context.Context, auth *Credentials) error {
	return c.replaceProfileAuth(ctx, c.activeProfile(), auth)
}
func (c *Catalog) replaceProfileAuth(ctx context.Context, profile string, auth *Credentials) error {
	c.authChange.Lock()
	defer c.authChange.Unlock()
	return c.replaceAuthLocked(ctx, profile, auth)
}

// replaceAuthLocked checks and saves a profile's session; the profile need
// not be active (a TV sign-in for Anna while Owner listens).
func (c *Catalog) replaceAuthLocked(ctx context.Context, profile string, auth *Credentials) error {
	profile = profileKey(profile)
	if err := validProfile(profile); err != nil {
		return err
	}
	if err := auth.validate(); err != nil {
		return err
	}
	copy := *auth
	if copy.isTV() && copy.Cookie != "" {
		if _, err := c.accountInfo(ctx, copy.cookieSession()); err != nil {
			return fmt.Errorf("cookies для треков 18+: %w", err)
		}
	}
	account, err := c.accountInfo(ctx, &copy)
	if err != nil {
		return err
	} // Keep the old session untouched if validation fails.
	path := profilePath(profile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New("не удалось создать каталог сессии")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".youtube-session-*")
	if err != nil {
		return errors.New("не удалось сохранить сессию")
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(copy)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.New("не удалось записать сессию; прежняя сохранена")
	}
	c.authMu.Lock()
	active := profileKey(c.profiles.active) == profile
	c.storeProfileAuthLocked(profile, &copy, AuthStatus{Configured: true, Checked: true, Valid: true, Account: account}, time.Now())
	c.authMu.Unlock()
	if active {
		c.clearPrivateCache()
	}
	return nil
}

// importAuth adds browser cookies to a TV sign-in of the same profile
// instead of replacing it.
func (c *Catalog) importAuth(ctx context.Context, profile string, auth *Credentials) error {
	c.authChange.Lock()
	defer c.authChange.Unlock()
	current, err := c.profileCredentials(profile)
	if err != nil {
		return err
	}
	if current.isTV() && auth != nil && !auth.isTV() {
		merged := *current
		merged.Cookie, merged.AuthUser, merged.PageID = auth.Cookie, auth.AuthUser, auth.PageID
		auth = &merged
	}
	return c.replaceAuthLocked(ctx, profile, auth)
}

func (c *Catalog) logout(profile string) error {
	profile = profileKey(profile)
	if err := validProfile(profile); err != nil {
		return err
	}
	c.authChange.Lock()
	defer c.authChange.Unlock()
	if err := os.Remove(profilePath(profile)); err != nil && !os.IsNotExist(err) {
		return errors.New("не удалось удалить сохранённую сессию")
	}
	c.authMu.Lock()
	active := profileKey(c.profiles.active) == profile
	c.storeProfileAuthLocked(profile, nil, AuthStatus{}, time.Time{})
	if !active {
		// A removed named profile is unknown again, not an empty one.
		delete(c.profiles.parked, profile)
	}
	c.authMu.Unlock()
	if active {
		c.clearPrivateCache()
	}
	c.forgetTVAccess()
	return nil
}

func (c *Catalog) clearPrivateCache() {
	c.mu.Lock()
	c.cache = map[string]catalogEntry{}
	c.streams = map[string]streamInfo{}
	c.mu.Unlock()
}

func (s *Server) authCommand(ctx context.Context, r request) response {
	switch r.Action {
	case "auth-accounts", "auth-discover":
		auth := r.Auth
		if r.Action == "auth-accounts" {
			auth = s.catalog.credentials()
		}
		if auth == nil {
			return s.catalogError(errNoAccount)
		}
		accounts, err := s.catalog.discoverAccounts(ctx, auth)
		if err != nil {
			return s.catalogError(err)
		}
		if r.Action == "auth-accounts" {
			for i := range accounts {
				accounts[i].Selected = accounts[i].AuthUser == auth.AuthUser && accounts[i].PageID == auth.PageID
			}
		}
		return response{Accounts: accounts}
	case "auth-profile":
		return s.profileCommand(r.Query)
	case "auth-select":
		if err := s.catalog.switchAccount(ctx, r.Query); err != nil {
			return s.catalogError(err)
		}
		status := s.catalog.authStatus()
		return response{Auth: &status}
	case "auth-import":
		if err := s.catalog.importAuth(ctx, r.Query, r.Auth); err != nil {
			return response{Error: err.Error()}
		}
		status := s.catalog.authStatus()
		return response{Auth: &status}
	case "auth-tv-start":
		login, err := s.catalog.startTVLogin(ctx, r.Query)
		if err != nil {
			return response{Error: err.Error()}
		}
		return response{TVLogin: &login}
	case "auth-tv-status":
		login := s.catalog.tvLoginStatus()
		out := response{TVLogin: &login}
		if login.Status == "done" {
			// The status of the profile that signed in, not of the one
			// that happens to be active.
			if status := s.catalog.authStatus(); status.Profile == profileKey(login.Profile) {
				out.Auth = &status
			} else {
				out.Profiles = s.catalog.listProfiles()
			}
		}
		return out
	case "auth-tv-cancel":
		s.catalog.cancelTVLogin()
		return response{TVLogin: &TVLoginState{Status: "idle"}}
	case "auth-logout":
		s.catalog.cancelTVLogin()
		if err := s.catalog.logout(r.Query); err != nil {
			return response{Error: err.Error()}
		}
		// Do not keep stale personal search results selectable after logout.
		s.mu.Lock()
		s.latestSearch = nil
		s.mu.Unlock()
		status := s.catalog.authStatus()
		return response{Auth: &status, Profiles: s.catalog.listProfiles()}
	case "auth-check":
		auth := s.catalog.credentials()
		err := s.catalog.checkAuth(ctx, auth)
		status := s.catalog.authStatus()
		if err != nil {
			return response{Auth: &status, Error: err.Error()}
		}
		return response{Auth: &status}
	default:
		status := s.catalog.authStatus()
		return response{Auth: &status, Profiles: s.catalog.listProfiles(), Hint: s.catalog.lastHint()}
	}

}

func printAuth(status *AuthStatus) {
	if status.Profile != "" && status.Profile != defaultProfile {
		fmt.Printf("Профиль: %s. ", status.Profile)
	}
	switch {
	case !status.Configured:
		fmt.Println("YouTube Music: вход не выполнен. ytm-alice login")
	case status.Checked && status.Valid:
		fmt.Println("YouTube Music: вход подтверждён, аккаунт подключён.")
	case status.Checked:
		fmt.Println("YouTube Music: сессия сохранена, проверка входа не прошла.")
	default:
		fmt.Println("YouTube Music: сессия сохранена. Проверка: ytm-alice auth check")
	}
}

func isLikedQuery(q string) bool {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "мои лайки", "понравившиеся", "liked":
		return true
	}
	return false
}
