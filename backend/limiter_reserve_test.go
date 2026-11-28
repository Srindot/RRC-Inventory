package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Every attempt is counted up front, so the limit holds without any
// failures being recorded afterwards.
func TestReserveCountsEveryAttempt(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	for i := 0; i < loginMaxFailures; i++ {
		if !l.reserve("10.0.0.1", now) {
			t.Fatalf("attempt %d refused, want allowed", i+1)
		}
	}
	if l.reserve("10.0.0.1", now) {
		t.Fatal("attempt past the limit allowed")
	}
	if !l.reserve("10.0.0.2", now) {
		t.Fatal("another address was blocked")
	}
	if !l.reserve("10.0.0.1", now.Add(loginWindow+time.Second)) {
		t.Fatal("still blocked after the window")
	}
}

// Parallel requests cannot all pass the check before any is counted.
func TestReserveIsAtomicUnderConcurrency(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.reserve("10.0.0.1", now) {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != loginMaxFailures {
		t.Fatalf("%d parallel attempts allowed, want %d", got, loginMaxFailures)
	}
}

// Only succeed clears the count: the login handler calls it on the target
// account's key once the password is right.
func TestReserveClearedOnlyBySucceed(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	for i := 0; i < loginMaxFailures; i++ {
		l.reserve("10.0.0.1", now)
	}
	if l.reserve("10.0.0.1", now) {
		t.Fatal("not blocked at the limit")
	}
	l.succeed("10.0.0.1")
	if !l.reserve("10.0.0.1", now) {
		t.Fatal("still blocked after a successful login")
	}
}

// A correct password gives back only its own attempt, so logging in to your
// own account between wrong guesses does not reset the IP's count.
func TestRefundDoesNotResetTheCount(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	for i := 0; i < loginMaxFailures-1; i++ {
		l.reserve("10.0.0.1", now) // wrong guesses
	}
	l.reserve("10.0.0.1", now) // own login, password right
	l.refund("10.0.0.1")
	if !l.reserve("10.0.0.1", now) {
		t.Fatal("one more attempt should be allowed after the refund")
	}
	if l.reserve("10.0.0.1", now) {
		t.Fatal("a refund must not reset the whole count")
	}
}
