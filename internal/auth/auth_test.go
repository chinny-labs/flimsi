package auth

import (
	"testing"
	"time"
)

func TestPasswordHashAndVerify(t *testing.T) {
	if err := CheckPassword("short"); err == nil {
		t.Fatal("expected short password error")
	}
	if err := CheckPassword("long-enough-pw"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	h, err := Hash("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify("correct-horse-battery-staple", h) {
		t.Fatal("expected password to verify")
	}
	if Verify("wrong-password", h) {
		t.Fatal("expected wrong password to fail")
	}
}

func TestRenderTicketRoundTrip(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_700_000_000, 0)
	tok := SignRenderTicket(key, "doc-123", 3, "public", now, 2*time.Hour)

	rt, err := VerifyRenderTicket(key, tok, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("verify failed: %v", err)
	}
	if rt.DocID != "doc-123" || rt.Rev != 3 || rt.Visibility != "public" {
		t.Fatalf("unexpected claims: %+v", rt)
	}

	if _, err := VerifyRenderTicket(key, tok, now.Add(3*time.Hour)); err == nil {
		t.Fatal("expected expired ticket error")
	}
	if _, err := VerifyRenderTicket([]byte("other-key-0123456789abcdef012345"), tok, now); err == nil {
		t.Fatal("expected wrong key error")
	}
}
