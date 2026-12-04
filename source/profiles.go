package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Named sign-ins for several people on one speaker. The old session file is
// profile "default"; others live in profiles/<name>.json next to it. Only one
// profile is active: queue and player stay shared. Quasar Bridge names the
// speaker of each utterance with the socket action auth-profile.
const defaultProfile = "default"

var profileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// unnamedSpeaker is the hint Quasar Bridge sends when an utterance ended with
// nobody named (its voicelabel.UnknownProfile). It is not an account: plain
// music keeps the current one, and personal music is refused with
// unnamedAnswer instead of playing the default account's likes to whoever
// spoke (30.11.2026: Anna's short «мои лайки» went unrecognised and played
// Owner's). No profile may take this name.
const (
	unnamedSpeaker = "unknown"
	unnamedAnswer  = "Не узнала голос — скажи ещё раз, чуть ближе."
)

// A hint names the speaker of the current utterance. Personal voice actions
// (recommendations, likes, playlists) use a hint not older than this and wait
// this long for one; without it they use the default profile.
var (
	profileHintFresh = 8 * time.Second
	profileHintWait  = 500 * time.Millisecond
)

type parkedAuth struct {
	auth      *Credentials
	result    AuthStatus
	checkedAt time.Time
}

// profileState lives in Catalog. The active profile's credentials stay in
// Catalog.auth; inactive ones that were used are parked here with their check.
type profileState struct {
	active   string // "" is default
	parked   map[string]parkedAuth
	hintMu   sync.Mutex // guards the hint fields
	hintAt   time.Time
	hintName string
	hintWake chan struct{}
}

type ProfileInfo struct {
	Name       string `json:"name"`
	Active     bool   `json:"active,omitempty"`
	Configured bool   `json:"configured"`
	Method     string `json:"method,omitempty"`
	Checked    bool   `json:"checked,omitempty"`
	Valid      bool   `json:"valid,omitempty"`
	Expired    bool   `json:"expired,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ProfileHint is the last speaker hint, without anything personal.
type ProfileHint struct {
	Profile string `json:"profile"`
	AgeMS   int64  `json:"age_ms"`
}

func profileKey(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return defaultProfile
	}
	return name
}

func validProfile(name string) error {
	if name == unnamedSpeaker {
		return errors.New("имя профиля " + unnamedSpeaker + " занято: так Quasar Bridge называет неузнанный голос")
	}
	if name == defaultProfile || profileNamePattern.MatchString(name) {
		return nil
	}
	return errors.New("имя профиля: латиница в нижнем регистре, цифры, «-» и «_», до 32 знаков")
}

func profilesDir() string { return filepath.Join(dataDir(), "profiles") }

func profilePath(name string) string {
	if profileKey(name) == defaultProfile {
		return credentialPath()
	}
	return filepath.Join(profilesDir(), name+".json")
}

// readCredentials reads a session file; a missing file is nil without error.
func readCredentials(path string) (*Credentials, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("не удалось открыть сохранённую сессию YouTube Music")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("файл сессии должен иметь права 600 и быть обычным файлом")
	}
	var auth Credentials
	if err := json.NewDecoder(io.LimitReader(f, maxControlRequestBytes)).Decode(&auth); err != nil {
		return nil, errors.New("повреждён файл сессии YouTube Music; выполните login снова")
	}
	if err := auth.validate(); err != nil {
		return nil, err
	}
	return &auth, nil
}

func (c *Catalog) activeProfile() string {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return profileKey(c.profiles.active)
}

// profileCredentials returns a copy of a profile's credentials, active or not.
func (c *Catalog) profileCredentials(name string) (*Credentials, error) {
	name = profileKey(name)
	c.authMu.RLock()
	auth, _, _, inMemory := c.profileAuthLocked(name)
	c.authMu.RUnlock()
	if inMemory {
		return auth, nil
	}
	return readCredentials(profilePath(name))
}

// profileAuthLocked copies a profile's credentials and their check from
// memory; inMemory=false means the profile is neither active nor parked and
// lives only in its file. Callers hold authMu (local patch: the copy
// is taken under the same lock as the "is it active" check, otherwise a voice
// switch in between handed out the other person's session).
func (c *Catalog) profileAuthLocked(name string) (auth *Credentials, result AuthStatus, checkedAt time.Time, inMemory bool) {
	name = profileKey(name)
	src, ok := c.profiles.parked[name]
	if profileKey(c.profiles.active) == name {
		src, ok = parkedAuth{auth: c.auth, result: c.authResult, checkedAt: c.authCheckedAt}, true
	}
	if !ok {
		return nil, AuthStatus{}, time.Time{}, false
	}
	if src.auth != nil {
		copy := *src.auth
		auth = &copy
	}
	return auth, src.result, src.checkedAt, true
}

// A personal request is pinned to the profile chosen for it (local patch
// a speaker hint of the next utterance switches the active profile
// at any moment, yet Anna's «мои лайки» must read her library to the end.
type authPinKey struct{}

type authPin struct {
	profile   string
	auth      *Credentials
	result    AuthStatus
	checkedAt time.Time
	epoch     uint64
}

func pinnedAuth(ctx context.Context) *authPin {
	p, _ := ctx.Value(authPinKey{}).(*authPin)
	return p
}

// pinProfile fixes a profile's credentials for every request made with ctx.
func (c *Catalog) pinProfile(ctx context.Context, name string) context.Context {
	name = profileKey(name)
	c.authMu.RLock()
	auth, result, checkedAt, inMemory := c.profileAuthLocked(name)
	epoch := c.authEpoch.Load()
	c.authMu.RUnlock()
	if !inMemory {
		// Unreadable or missing: no account, never the active one.
		auth, _ = readCredentials(profilePath(name))
	}
	return context.WithValue(ctx, authPinKey{}, &authPin{profile: name, auth: auth, result: result, checkedAt: checkedAt, epoch: epoch})
}

// credentialsFor is credentials() unless ctx is pinned to a profile.
func (c *Catalog) credentialsFor(ctx context.Context) *Credentials {
	p := pinnedAuth(ctx)
	if p == nil {
		return c.credentials()
	}
	if p.auth == nil {
		return nil
	}
	copy := *p.auth
	return &copy
}

// cacheScope keys cached private results by account: the epoch and profile
// of a pinned request, otherwise the active ones.
func (c *Catalog) cacheScope(ctx context.Context) string {
	if p := pinnedAuth(ctx); p != nil {
		return fmt.Sprintf("%d:%s", p.epoch, p.profile)
	}
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return fmt.Sprintf("%d:%s", c.authEpoch.Load(), profileKey(c.profiles.active))
}

// storeProfileAuth records a checked (or removed) session of a profile.
// Callers hold authMu.
func (c *Catalog) storeProfileAuthLocked(name string, auth *Credentials, result AuthStatus, checkedAt time.Time) {
	if profileKey(c.profiles.active) == profileKey(name) {
		c.auth, c.authResult, c.authCheckedAt = auth, result, checkedAt
		c.authEpoch.Add(1)
		return
	}
	if c.profiles.parked == nil {
		c.profiles.parked = map[string]parkedAuth{}
	}
	c.profiles.parked[profileKey(name)] = parkedAuth{auth: auth, result: result, checkedAt: checkedAt}
}

// useProfile makes a profile active in memory; files are not touched. An
// unknown profile is an error and keeps the current one.
func (c *Catalog) useProfile(name string) (bool, error) {
	name = profileKey(name)
	if err := validProfile(name); err != nil {
		return false, err
	}
	if c.activeProfile() == name {
		return false, nil
	}
	fromDisk, diskErr := readCredentials(profilePath(name))
	c.authMu.Lock()
	if profileKey(c.profiles.active) == name {
		c.authMu.Unlock()
		return false, nil
	}
	next, parked := c.profiles.parked[name]
	if !parked {
		if diskErr != nil {
			c.authMu.Unlock()
			return false, diskErr
		}
		if fromDisk == nil && name != defaultProfile {
			c.authMu.Unlock()
			return false, errors.New("профиль " + name + " не найден; вход: ytm-alice login tv --profile " + name)
		}
		next = parkedAuth{auth: fromDisk}
	}
	if c.profiles.parked == nil {
		c.profiles.parked = map[string]parkedAuth{}
	}
	c.profiles.parked[profileKey(c.profiles.active)] = parkedAuth{auth: c.auth, result: c.authResult, checkedAt: c.authCheckedAt}
	delete(c.profiles.parked, name)
	c.profiles.active = name
	c.auth, c.authResult, c.authCheckedAt = next.auth, next.result, next.checkedAt
	c.authEpoch.Add(1)
	c.authMu.Unlock()
	c.clearPrivateCache()
	return true, nil
}

// noteHint records that the speaker of the current utterance is known and
// wakes personal actions waiting for it.
func (c *Catalog) noteHint(name string) {
	c.profiles.hintMu.Lock()
	c.profiles.hintAt, c.profiles.hintName = time.Now(), profileKey(name)
	if c.profiles.hintWake != nil {
		close(c.profiles.hintWake)
		c.profiles.hintWake = nil
	}
	c.profiles.hintMu.Unlock()
}

func (c *Catalog) hint() (time.Time, string, <-chan struct{}) {
	c.profiles.hintMu.Lock()
	defer c.profiles.hintMu.Unlock()
	if c.profiles.hintWake == nil {
		c.profiles.hintWake = make(chan struct{})
	}
	return c.profiles.hintAt, c.profiles.hintName, c.profiles.hintWake
}

func (c *Catalog) lastHint() *ProfileHint {
	at, name, _ := c.hint()
	if at.IsZero() {
		return nil
	}
	return &ProfileHint{Profile: name, AgeMS: time.Since(at).Milliseconds()}
}

// profiles lists default and every profile file with what is known about it.
func (c *Catalog) listProfiles() []ProfileInfo {
	names := map[string]bool{defaultProfile: true}
	if entries, err := os.ReadDir(profilesDir()); err == nil {
		for _, e := range entries {
			name := strings.TrimSuffix(e.Name(), ".json")
			if e.Type().IsRegular() && name != e.Name() && name != defaultProfile && profileNamePattern.MatchString(name) {
				names[name] = true
			}
		}
	}
	active := c.activeProfile()
	names[active] = true
	list := []ProfileInfo{}
	for name := range names {
		info := ProfileInfo{Name: name, Active: name == active}
		var auth *Credentials
		var result AuthStatus
		c.authMu.RLock()
		parked, isParked := c.profiles.parked[name]
		if info.Active {
			auth, result = c.auth, c.authResult
		} else if isParked {
			auth, result = parked.auth, parked.result
		}
		c.authMu.RUnlock()
		if !info.Active && !isParked {
			var err error
			if auth, err = readCredentials(profilePath(name)); err != nil {
				info.Error = err.Error()
			}
		}
		if auth != nil {
			info.Configured, info.Method = true, "cookies"
			if auth.isTV() {
				info.Method = "tv"
			}
			info.Checked, info.Valid, info.Expired = result.Checked, result.Valid, result.Expired
		}
		list = append(list, info)
	}
	sort.Slice(list, func(i, j int) bool {
		if (list[i].Name == defaultProfile) != (list[j].Name == defaultProfile) {
			return list[i].Name == defaultProfile
		}
		return list[i].Name < list[j].Name
	})
	return list
}

// personalAction is a request that reads one person's library.
func personalAction(action, query string) bool {
	switch action {
	case "recommendations", "liked", "playlists", "playlist", "like", "dislike":
		return true
	case "play":
		return isLikedQuery(query)
	}
	return false
}

// voiceProfile picks the account for a personal voice action: the hint of
// this utterance when Bridge already sent it, otherwise wait briefly for it
// and fall back to default. A hint from before the utterance started (another
// person a few seconds ago) does not count. The returned context is pinned to
// the chosen profile: the next speaker's hint does not change this request.
// named is false when Bridge said nobody was recognised and no name came
// within the wait: the caller refuses instead of playing anyone's library.
func (s *Server) voiceProfile(ctx context.Context) (pinned context.Context, named bool) {
	started := time.Unix(0, s.listenAt.Load())
	if s.listenAt.Load() == 0 {
		started = time.Time{}
	}
	began := time.Now()
	timer := time.NewTimer(profileHintWait)
	defer timer.Stop()
	unnamed := false
	for {
		at, name, wake := s.catalog.hint()
		// Bridge may know the speaker a moment before the station reports
		// listening; allow a second of slack.
		fresh := !at.IsZero() && time.Since(at) <= profileHintFresh && (started.IsZero() || !at.Before(started.Add(-time.Second)))
		// «Nobody recognised» comes at the end of ASR, and a match can still
		// follow it: wait out the rest of profileHintWait for a name.
		unnamed = fresh && name == unnamedSpeaker
		if fresh && !unnamed {
			if s.catalog.activeProfile() == name {
				log.Printf("voice profile: %s (hint, waited %d ms)", name, time.Since(began).Milliseconds())
				return s.catalog.pinProfile(ctx, name), true
			}
			// The speaker has no profile here (auth-profile failed): their
			// personal music is not the previous speaker's either.
			return s.fallbackProfile(ctx, "hint "+name+" unknown"), true
		}
		select {
		case <-wake:
		case <-timer.C:
			if unnamed {
				log.Printf("voice profile: refused (speaker not recognised, waited %d ms)", time.Since(began).Milliseconds())
				return ctx, false
			}
			return s.fallbackProfile(ctx, "no fresh hint"), true
		case <-ctx.Done():
			return ctx, true
		}
	}
}

// sayUnnamed answers a personal voice action whose speaker Bridge did not
// recognise.
func (s *Server) sayUnnamed() {
	s.speechMu.Lock()
	defer s.speechMu.Unlock()
	if err := speakOwned(unnamedAnswer); err != nil {
		log.Print("unnamed speaker answer not confirmed")
	}
}

func (s *Server) fallbackProfile(ctx context.Context, reason string) context.Context {
	changed, err := s.catalog.useProfile(defaultProfile)
	if err != nil {
		log.Print("voice profile: default not available: " + logSafe(err.Error()))
	} else {
		log.Printf("voice profile: %s (%s, switched=%t)", defaultProfile, reason, changed)
	}
	return s.catalog.pinProfile(ctx, defaultProfile)
}

// profileCommand handles auth-profile: Bridge names the speaker of an
// utterance. The hint is recorded even for an unknown profile, so a personal
// action of that person does not borrow the previous speaker's account.
func (s *Server) profileCommand(name string) response {
	name = profileKey(name)
	if name == unnamedSpeaker {
		// Nobody recognised: remember it for personal actions, keep the account.
		s.catalog.noteHint(name)
		status := s.catalog.authStatus()
		return response{Auth: &status}
	}
	if err := validProfile(name); err != nil {
		return response{Error: err.Error()}
	}
	_, err := s.catalog.useProfile(name)
	s.catalog.noteHint(name)
	if err != nil {
		return response{Error: err.Error()}
	}
	status := s.catalog.authStatus()
	return response{Auth: &status}
}

// profileFlag takes «--profile NAME» out of CLI arguments.
func profileFlag(args []string) (string, []string, bool) {
	profile, rest := "", []string{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--profile" {
			if i+1 >= len(args) || profile != "" {
				return "", nil, false
			}
			profile = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return profile, rest, true
}

func printProfiles(list []ProfileInfo, hint *ProfileHint) {
	if len(list) == 0 {
		return
	}
	fmt.Println("Профили:")
	for _, p := range list {
		mark := " "
		if p.Active {
			mark = "*"
		}
		state := "вход не выполнен"
		switch {
		case p.Error != "":
			state = "ошибка: " + p.Error
		case !p.Configured:
		case p.Checked && p.Valid:
			state = p.Method + ", вход подтверждён"
		case p.Expired:
			state = p.Method + ", сессия истекла"
		case p.Checked:
			state = p.Method + ", проверка не прошла"
		default:
			state = p.Method + ", не проверялся"
		}
		fmt.Printf(" %s %s — %s\n", mark, p.Name, state)
	}
	if hint != nil {
		fmt.Printf("Подсказка Bridge: %s, %.1f с назад\n", hint.Profile, float64(hint.AgeMS)/1000)
	}
}
