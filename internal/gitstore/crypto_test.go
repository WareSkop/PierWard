package gitstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func TestGenerateValidateAndRoundtripArmor(t *testing.T) {
	kp, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair failed: %v", err)
	}
	if !strings.HasPrefix(kp.PublicKey, "age1") || !strings.HasPrefix(kp.PrivateKey, "AGE-SECRET-KEY-1") {
		t.Fatalf("unexpected key format: %+v", kp)
	}
	if err := ValidatePublicKey(kp.PublicKey); err != nil {
		t.Fatalf("ValidatePublicKey failed: %v", err)
	}
	if err := ValidatePublicKey(""); err == nil {
		t.Fatal("expected error for empty public key")
	}
	if err := ValidatePublicKey("not-a-key"); err == nil {
		t.Fatal("expected error for invalid public key")
	}

	derived, err := ValidatePrivateKey(kp.PrivateKey)
	if err != nil || derived != kp.PublicKey {
		t.Fatalf("ValidatePrivateKey got (%q, %v), want %q", derived, err, kp.PublicKey)
	}
	if _, err := ValidatePrivateKey(""); err == nil {
		t.Fatal("expected error for empty private key")
	}
	if _, err := ValidatePrivateKey("AGE-SECRET-KEY-1INVALID"); err == nil {
		t.Fatal("expected error for invalid private key")
	}

	plain := "DB_PASSWORD=super_secret_value\nAPI_TOKEN=tok-123\n"
	cipher, err := EncryptArmor(plain, kp.PublicKey)
	if err != nil {
		t.Fatalf("EncryptArmor failed: %v", err)
	}
	if strings.Contains(cipher, "super_secret_value") {
		t.Fatal("ciphertext must not contain plaintext")
	}
	if !strings.Contains(cipher, "BEGIN AGE ENCRYPTED FILE") {
		t.Fatalf("expected ASCII-armored output, got %q", cipher)
	}

	got, err := DecryptArmor(cipher, kp.PrivateKey)
	if err != nil {
		t.Fatalf("DecryptArmor failed: %v", err)
	}
	if got != plain {
		t.Fatalf("roundtrip mismatch: got %q want %q", got, plain)
	}

	// Empty plaintext roundtrip
	emptyCipher, err := EncryptArmor("", kp.PublicKey)
	if err != nil {
		t.Fatalf("EncryptArmor empty failed: %v", err)
	}
	emptyGot, err := DecryptArmor(emptyCipher, kp.PrivateKey)
	if err != nil || emptyGot != "" {
		t.Fatalf("empty roundtrip failed: got %q err=%v", emptyGot, err)
	}

	// Wrong private key must fail cleanly
	kp2, _ := GenerateKeyPair()
	if _, err := DecryptArmor(cipher, kp2.PrivateKey); err == nil {
		t.Fatal("expected DecryptArmor with wrong key to fail")
	}
	// Corrupted ciphertext & invalid args
	if _, err := DecryptArmor("corrupted-data", kp.PrivateKey); err == nil {
		t.Fatal("expected DecryptArmor on corrupted ciphertext to fail")
	}
	if _, err := DecryptArmor("", kp.PrivateKey); err == nil {
		t.Fatal("expected DecryptArmor on empty ciphertext to fail")
	}
	if _, err := EncryptArmor("x"); err == nil {
		t.Fatal("expected EncryptArmor without keys to fail")
	}
	if _, err := EncryptArmor("x", "invalid-pub"); err == nil {
		t.Fatal("expected EncryptArmor with invalid key to fail")
	}
}

func TestDecryptBinaryFallback(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("generate identity: %v", err)
	}
	var rawCipher strings.Builder
	w, err := age.Encrypt(&rawCipher, id.Recipient())
	if err != nil {
		t.Fatalf("age.Encrypt: %v", err)
	}
	_, _ = w.Write([]byte("BINARY_SECRET=1\n"))
	_ = w.Close()

	got, err := DecryptArmor(rawCipher.String(), id.String())
	if err != nil || got != "BINARY_SECRET=1\n" {
		t.Fatalf("binary fallback failed: got=%q err=%v", got, err)
	}
}

func TestKeyStoreLifecycleAndLocking(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "nested", "age.key")
	ks, err := NewKeyStore(keyFile)
	if err != nil {
		t.Fatalf("NewKeyStore failed: %v", err)
	}
	if st := ks.Status(); st.HasPublicKey || st.HasPrivateKey {
		t.Fatalf("expected empty initial status, got %+v", st)
	}
	if _, err := ks.Encrypt("abc"); err == nil {
		t.Fatal("expected Encrypt without key to fail")
	}
	if _, err := ks.Decrypt("abc"); err == nil {
		t.Fatal("expected Decrypt without key to fail")
	}

	kp, err := ks.GenerateAndSave(true)
	if err != nil {
		t.Fatalf("GenerateAndSave failed: %v", err)
	}
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatalf("stat keyFile: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on age.key, got %04o", info.Mode().Perm())
	}

	// Reload from disk into fresh KeyStore
	ks2, err := NewKeyStore(keyFile)
	if err != nil {
		t.Fatalf("reload NewKeyStore failed: %v", err)
	}
	st2 := ks2.Status()
	if !st2.HasPublicKey || !st2.HasPrivateKey || !st2.Persisted || st2.PublicKey != kp.PublicKey {
		t.Fatalf("reloaded KeyStore mismatch: %+v", st2)
	}

	enc, err := ks2.Encrypt("SECRET=42")
	if err != nil {
		t.Fatalf("ks2.Encrypt failed: %v", err)
	}
	dec, err := ks2.Decrypt(enc)
	if err != nil || dec != "SECRET=42" {
		t.Fatalf("ks2.Decrypt failed: got=%q err=%v", dec, err)
	}

	// Lock clears private key in RAM while preserving encrypt capability
	ks2.Lock()
	if st := ks2.Status(); !st.HasPublicKey || st.HasPrivateKey {
		t.Fatalf("expected locked status, got %+v", st)
	}
	if _, err := ks2.Decrypt(enc); err == nil {
		t.Fatal("expected Decrypt to fail when locked")
	}
	if _, err := ks2.Encrypt("NEW=1"); err != nil {
		t.Fatalf("expected Encrypt to still work when locked: %v", err)
	}

	// Mismatched public/private key must fail
	kpOther, _ := GenerateKeyPair()
	if err := ks2.SetKeys(kpOther.PublicKey, kp.PrivateKey, false); err == nil {
		t.Fatal("expected mismatched public/private key error")
	}
	if err := ks2.SetKeys("", "", false); err == nil {
		t.Fatal("expected empty SetKeys error")
	}

	// Corrupted key file on disk returns clean error instead of panicking
	badFile := filepath.Join(t.TempDir(), "bad.key")
	_ = os.WriteFile(badFile, []byte("{corrupt json"), 0o600)
	if _, err := NewKeyStore(badFile); err == nil {
		t.Fatal("expected error loading corrupt key file")
	}
}
