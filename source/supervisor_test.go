package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestMain lets supervise() start this test binary as a stand-in "serve".
func TestMain(m *testing.M) {
	if os.Getenv("YTM_TEST_FAKE_SERVE") == "1" && len(os.Args) > 1 && os.Args[len(os.Args)-1] == "serve" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Local patch: two «daemon start» at once used to
// leave two supervisors on one PID file; «daemon stop» stopped one, the other
// kept restarting serve. The second supervisor must give up at once.
func TestSecondSupervisorGivesUp(t *testing.T) {
	t.Setenv("YTM_TEST_FAKE_SERVE", "1")
	t.Setenv("YTM_ALICE_RUN_DIR", t.TempDir())
	first := make(chan error, 1)
	go func() { first <- supervise() }()
	pidFile := filepath.Join(runDir(), "supervisor.pid")
	for deadline := time.Now().Add(3 * time.Second); ; {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first supervisor did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	second := make(chan error, 1)
	go func() { second <- supervise() }()
	var failed string
	select {
	case err := <-second:
		if err != nil {
			failed = "second supervisor: " + err.Error()
		}
	case <-time.After(2 * time.Second):
		failed = "second supervisor kept running next to the first"
	}
	// Both supervisors (if two run) stop on SIGTERM and stop their serve.
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case <-first:
	case <-time.After(8 * time.Second):
		t.Fatal("first supervisor did not stop")
	}
	if failed != "" {
		t.Fatal(failed)
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatal("PID file left behind")
	}
}
