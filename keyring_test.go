package main

import (
	"os"
	"testing"

	"github.com/zalando/go-keyring"
)

// TestKeyringRoundTrip exercises the real OS secret store under a separate
// service name. Opt in with SHELL10_KEYRING_TEST=1.
func TestKeyringRoundTrip(t *testing.T) {
	if os.Getenv("SHELL10_KEYRING_TEST") != "1" {
		t.Skip("set SHELL10_KEYRING_TEST=1 to use the real OS secret store")
	}
	const svc, user = "shell10-test", "roundtrip"
	if err := keyring.Set(svc, user, "sk-test-123"); err != nil {
		t.Fatal(err)
	}
	got, err := keyring.Get(svc, user)
	if err != nil || got != "sk-test-123" {
		t.Fatalf("get: %q %v", got, err)
	}
	if err := keyring.Delete(svc, user); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get(svc, user); err != keyring.ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
