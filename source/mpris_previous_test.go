package main

import (
	"testing"
	"time"
)

// maind sends two AVRCP Previous ~100 ms apart for one voice "назад".
func TestMPRISPreviousPairStepsOneTrackBack(t *testing.T) {
	t.Setenv("YTM_ALICE_DATA", t.TempDir())
	queue := []Track{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}, {ID: "ccccccccccc"}, {ID: "ddddddddddd"}}
	clock := time.Unix(1_800_000_000, 0)
	// closing: start() returns at once, so no catalog or player process is needed.
	s := &Server{state: State{Status: "playing", Queue: queue}, closing: true}
	m := &mediaPlayer{server: s, now: func() time.Time { return clock }}
	set := func(index int, positionMS int64) {
		s.mu.Lock()
		s.state.Index, s.state.PositionMS = index, positionMS
		s.mu.Unlock()
	}
	previous := func(after time.Duration) int {
		t.Helper()
		clock = clock.Add(after)
		if err := m.Previous(); err != nil {
			t.Fatalf("Previous failed: %v", err)
		}
		return s.snapshot().Index
	}
	for _, tc := range []struct {
		name          string
		index         int
		positionMS    int64
		first, second int
	}{
		{"long into the track: restart, then previous", 3, 60000, 3, 2},
		{"track start: previous, second half ignored", 3, 1000, 2, 2},
		{"first track, long into it: stays, no error", 0, 60000, 0, 0},
		{"first track, at its start: stays, no error", 0, 1000, 0, 0},
		{"second track, at its start: first track", 1, 1000, 0, 0},
	} {
		set(tc.index, tc.positionMS)
		if got := previous(10 * time.Second); got != tc.first {
			t.Fatalf("%s: first Previous -> %d, want %d", tc.name, got, tc.first)
		}
		if got := previous(100 * time.Millisecond); got != tc.second {
			t.Fatalf("%s: second Previous -> %d, want %d", tc.name, got, tc.second)
		}
	}
	// Two deliberate commands seconds apart at a track start each step back.
	set(3, 1000)
	if previous(10*time.Second) != 2 || previous(2*time.Second) != 1 {
		t.Fatal("separate Previous commands did not each step back")
	}
}
