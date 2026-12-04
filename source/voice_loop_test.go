package main

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// An idle Alice sends nothing for minutes. The event subscription must stay
// one connection instead of being re-dialed after every quiet gap.
func TestVoiceLoopKeepsIdleConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			defer c.Close()
		}
	}()

	old := voiceIPCAddress
	voiceIPCAddress = func() string { return ln.Addr().String() }
	defer func() { voiceIPCAddress = old }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		(&Server{}).voiceLoop(ctx)
		close(done)
	}()

	time.Sleep(3 * time.Second) // longer than the old 2 s read deadline
	if n := accepted.Load(); n != 1 {
		t.Fatalf("connections to aliced while idle: %d, want 1", n)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("voiceLoop did not stop after cancel")
	}
}

// The voice loop marks when Alice starts listening, so a speaker hint of the
// previous utterance is not taken for this one (profiles.go).
func TestVoiceLoopMarksListeningStart(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		frameWrite(c, pb(3, pi(1, 0)))
		frameWrite(c, pb(3, pi(1, 1)))
		time.Sleep(time.Second)
	}()
	old := voiceIPCAddress
	voiceIPCAddress = func() string { return ln.Addr().String() }
	defer func() { voiceIPCAddress = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{}
	before := time.Now().UnixNano()
	go s.voiceLoop(ctx)
	deadline := time.Now().Add(time.Second)
	for s.listenAt.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if at := s.listenAt.Load(); at < before {
		t.Fatalf("listening start not marked: %d", at)
	}
}
