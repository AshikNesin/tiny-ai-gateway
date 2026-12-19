package gateway

import (
	"strings"
	"testing"
)

func TestSealRoundTrip(t *testing.T) {
	t.Setenv(MasterKeyEnv, "a long random master key")
	ref, err := Seal("  sk-ant-123  ")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref, "enc:") || strings.Contains(ref, "sk-ant") {
		t.Fatalf("ref %q", ref)
	}
	if again, _ := Seal("sk-ant-123"); again == ref {
		t.Fatal("two seals of one key are identical: the nonce is not random")
	}
	s, err := resolveSecret(ref)
	if err != nil || s.Reveal() != "sk-ant-123" {
		t.Fatalf("resolve: %q %v", s.Reveal(), err)
	}
	// One changed character is detected, not decrypted into garbage.
	bad := ref[:len(ref)-2] + map[bool]string{true: "AA", false: "BB"}[!strings.HasSuffix(ref, "AA")]
	if _, err := resolveSecret(bad); err == nil {
		t.Fatal("tampered value decrypted")
	}
	t.Setenv(MasterKeyEnv, "another key")
	if _, err := resolveSecret(ref); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("wrong master key: %v", err)
	}
	t.Setenv(MasterKeyEnv, "")
	if err := RequireMasterKey(); err == nil || !strings.Contains(err.Error(), "openssl rand") {
		t.Fatalf("start without a master key: %v", err)
	}
	if _, err := Seal("x"); err != ErrNoMasterKey {
		t.Fatalf("no master key: %v", err)
	}
	if describeRef(ref) != "stored (encrypted)" || describeRef("env:A") != "env:A" {
		t.Fatal("describe")
	}
}
