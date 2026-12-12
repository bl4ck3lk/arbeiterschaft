package crypto

import (
	"errors"
	"testing"
)

func TestSealOpenAndTamper(t *testing.T) {
	k, err := Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ct, _ := k.Seal([]byte("sk-secret"), "connections.key")
	ct2, _ := k.Seal([]byte("sk-secret"), "connections.key")
	if string(ct) == string(ct2) {
		t.Error("nonce must be fresh per value")
	}
	if pt, err := k.Open(ct, "connections.key"); err != nil || string(pt) != "sk-secret" {
		t.Fatalf("open: %q %v", pt, err)
	}
	if _, err := k.Open(ct, "other.column"); err == nil {
		t.Error("aad mismatch must fail")
	}
	bad := append([]byte(nil), ct...)
	bad[len(bad)-1] ^= 1
	if _, err := k.Open(bad, "connections.key"); err == nil {
		t.Error("changed ciphertext must fail")
	}
	other, _ := Generate(t.TempDir())
	if _, err := other.Open(ct, "connections.key"); err == nil {
		t.Error("wrong key must fail")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("want ErrKeyMissing, got %v", err)
	}
	k, _ := Generate(dir)
	ct, _ := k.Seal([]byte("x"), "a")
	k2, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k2.Open(ct, "a"); err != nil {
		t.Fatal(err)
	}
}
