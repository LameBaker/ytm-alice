package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Local patch: a profile's credentials are read
// under the same lock that tells whether the profile is active. Otherwise a
// voice switch between the check and the read hands out another person's
// session (Owner's TV token saved into Anna's profile by a cookie import).
func TestProfileCredentialsNeverReturnAnotherProfile(t *testing.T) {
	s := profileServer(t)
	c := s.catalog
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			c.useProfile("anna")
			c.useProfile(defaultProfile)
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	wrong := 0
	for i := 0; time.Now().Before(deadline) && wrong == 0; i++ {
		auth, err := c.profileCredentials("anna")
		if err != nil {
			t.Fatal(err)
		}
		if auth == nil || auth.Cookie != "SAPISID=anna" {
			wrong++
		}
	}
	close(stop)
	wg.Wait()
	if wrong > 0 {
		t.Fatal("profileCredentials(anna) returned another profile's session")
	}
}

// a personal voice action keeps the account it picked. A new
// speaker hint during the pause before the request (or during it) must not
// make Anna's «мои лайки» read Owner's library.
func TestPersonalVoiceActionKeepsItsProfile(t *testing.T) {
	shortHintTimes(t)
	s := profileServer(t)
	var requests, foreign atomic.Int32
	s.catalog.http = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if !strings.Contains(r.Header.Get("Cookie"), "SAPISID=anna") {
			foreign.Add(1)
		}
		// No library: the action ends with an error and nothing plays.
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
	})}
	s.listenAt.Store(time.Now().UnixNano())
	s.profileCommand("anna")
	// Owner speaks while Anna's request waits: Bridge names him.
	time.AfterFunc(30*time.Millisecond, func() { s.profileCommand(defaultProfile) })
	s.command(context.Background(), request{Action: "voice", Query: "включи мои лайки"})
	if requests.Load() == 0 {
		t.Fatal("no request reached YouTube")
	}
	if foreign.Load() != 0 {
		t.Fatalf("%d of %d requests used another profile's session", foreign.Load(), requests.Load())
	}
}
