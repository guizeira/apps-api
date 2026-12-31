package ratelimit

import (
	"testing"
	"time"
)

func TestAllowUnderLimit(t *testing.T) {
	l := New(3, time.Minute)
	for i := 0; i < 3; i++ {
		ok, _ := l.Allow("alice")
		if !ok {
			t.Fatalf("attempt %d: want allow, got deny", i+1)
		}
	}
	ok, retry := l.Allow("alice")
	if ok {
		t.Fatalf("4th attempt: want deny, got allow")
	}
	if retry <= 0 || retry > time.Minute {
		t.Fatalf("retryAfter out of range: %v", retry)
	}
}

func TestSeparateIdentities(t *testing.T) {
	l := New(1, time.Minute)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatalf("a first: want allow")
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatalf("b first: want allow (different identity)")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatalf("a second: want deny (hit limit)")
	}
}

func TestWindowRolloff(t *testing.T) {
	l := New(2, 10*time.Millisecond)
	l.Allow("c")
	l.Allow("c")
	if ok, _ := l.Allow("c"); ok {
		t.Fatalf("want deny while in window")
	}
	time.Sleep(15 * time.Millisecond)
	if ok, _ := l.Allow("c"); !ok {
		t.Fatalf("want allow after window rolled off")
	}
}
