package gitstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"filippo.io/age"
	"filippo.io/age/armor"
)

// KeyPair holds a newly generated X25519 age key pair.
type KeyPair struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

// KeyStatus describes the current key state in KeyStore without exposing the private key.
type KeyStatus struct {
	HasPublicKey  bool   `json:"has_public_key"`
	HasPrivateKey bool   `json:"has_private_key"`
	PublicKey     string `json:"public_key,omitempty"`
	Persisted     bool   `json:"persisted"`
}

type persistedKeyFile struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

// GenerateKeyPair creates a new native X25519 age identity and its public recipient.
func GenerateKeyPair() (KeyPair, error) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return KeyPair{}, fmt.Errorf("generate age identity: %w", err)
	}
	return KeyPair{
		PublicKey:  id.Recipient().String(),
		PrivateKey: id.String(),
	}, nil
}

// ValidatePublicKey verifies that pub is a valid age X25519 recipient (age1...).
func ValidatePublicKey(pub string) error {
	pub = strings.TrimSpace(pub)
	if pub == "" {
		return errors.New("age public key is empty")
	}
	if _, err := age.ParseX25519Recipient(pub); err != nil {
		return fmt.Errorf("invalid age public key: %w", err)
	}
	return nil
}

// ValidatePrivateKey verifies an age private key (AGE-SECRET-KEY-1...) and returns its public key.
func ValidatePrivateKey(priv string) (string, error) {
	priv = strings.TrimSpace(priv)
	if priv == "" {
		return "", errors.New("age private key is empty")
	}
	id, err := age.ParseX25519Identity(priv)
	if err != nil {
		return "", fmt.Errorf("invalid age private key: %w", err)
	}
	return id.Recipient().String(), nil
}

// EncryptArmor encrypts plaintext using one or more age public keys into ASCII-armored format.
func EncryptArmor(plaintext string, publicKeys ...string) (string, error) {
	if len(publicKeys) == 0 {
		return "", errors.New("at least one age public key is required")
	}
	recipients := make([]age.Recipient, 0, len(publicKeys))
	for _, raw := range publicKeys {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		rec, err := age.ParseX25519Recipient(trimmed)
		if err != nil {
			return "", fmt.Errorf("parse age recipient: %w", err)
		}
		recipients = append(recipients, rec)
	}
	if len(recipients) == 0 {
		return "", errors.New("no valid age public keys provided")
	}

	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	ew, err := age.Encrypt(aw, recipients...)
	if err != nil {
		return "", fmt.Errorf("init age encryption: %w", err)
	}
	if _, err := io.WriteString(ew, plaintext); err != nil {
		_ = ew.Close()
		return "", fmt.Errorf("write plaintext to age stream: %w", err)
	}
	if err := ew.Close(); err != nil {
		return "", fmt.Errorf("finalize age encryption: %w", err)
	}
	if err := aw.Close(); err != nil {
		return "", fmt.Errorf("finalize age armor: %w", err)
	}
	return buf.String(), nil
}

// DecryptArmor decrypts an ASCII-armored (or raw binary) age ciphertext using privateKey.
func DecryptArmor(ciphertext, privateKey string) (string, error) {
	if strings.TrimSpace(ciphertext) == "" {
		return "", errors.New("ciphertext is empty")
	}
	id, err := age.ParseX25519Identity(strings.TrimSpace(privateKey))
	if err != nil {
		return "", fmt.Errorf("invalid age private key: %w", err)
	}

	var src io.Reader = strings.NewReader(ciphertext)
	if strings.Contains(ciphertext, armor.Header) {
		src = armor.NewReader(src)
	}
	r, err := age.Decrypt(src, id)
	if err != nil {
		return "", fmt.Errorf("age decrypt: %w", err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("read decrypted payload: %w", err)
	}
	return string(plain), nil
}

// KeyStore manages the Hub's age public and optional private key safely in memory and optionally on disk (0600).
type KeyStore struct {
	mu          sync.RWMutex
	keyFilePath string
	pub         string
	priv        string
	persisted   bool
}

// NewKeyStore initializes a KeyStore and loads any persisted key from keyFilePath if present.
func NewKeyStore(keyFilePath string) (*KeyStore, error) {
	ks := &KeyStore{keyFilePath: strings.TrimSpace(keyFilePath)}
	if ks.keyFilePath != "" {
		if err := ks.loadFromDisk(); err != nil {
			return ks, err
		}
	}
	return ks, nil
}

func (ks *KeyStore) loadFromDisk() error {
	b, err := os.ReadFile(ks.keyFilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read age key file: %w", err)
	}
	raw := strings.TrimSpace(string(b))
	if raw == "" {
		return nil
	}
	var pf persistedKeyFile
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &pf); err != nil {
			return fmt.Errorf("parse age key file: %w", err)
		}
	} else {
		pf.PrivateKey = raw
	}
	if pf.PrivateKey != "" {
		derivedPub, err := ValidatePrivateKey(pf.PrivateKey)
		if err != nil {
			return err
		}
		if pf.PublicKey != "" && pf.PublicKey != derivedPub {
			return errors.New("persisted age key pair mismatch")
		}
		ks.pub = derivedPub
		ks.priv = strings.TrimSpace(pf.PrivateKey)
		ks.persisted = true
		return nil
	}
	if pf.PublicKey != "" {
		if err := ValidatePublicKey(pf.PublicKey); err != nil {
			return err
		}
		ks.pub = strings.TrimSpace(pf.PublicKey)
	}
	return nil
}

// Status returns the non-sensitive key availability state.
func (ks *KeyStore) Status() KeyStatus {
	ks.mu.RLock()
	defer ks.mu.RUnlock()
	return KeyStatus{
		HasPublicKey:  ks.pub != "",
		HasPrivateKey: ks.priv != "",
		PublicKey:     ks.pub,
		Persisted:     ks.persisted,
	}
}

// GenerateAndSave creates a new age key pair and stores it in memory (and on disk if persist is true).
func (ks *KeyStore) GenerateAndSave(persist bool) (KeyPair, error) {
	kp, err := GenerateKeyPair()
	if err != nil {
		return KeyPair{}, err
	}
	if err := ks.SetKeys(kp.PublicKey, kp.PrivateKey, persist); err != nil {
		return KeyPair{}, err
	}
	return kp, nil
}

// SetKeys validates and sets the active age public and/or private key.
func (ks *KeyStore) SetKeys(pub, priv string, persist bool) error {
	pub = strings.TrimSpace(pub)
	priv = strings.TrimSpace(priv)

	if pub == "" && priv == "" {
		return errors.New("either public_key or private_key must be provided")
	}

	var derivedPub string
	if priv != "" {
		var err error
		derivedPub, err = ValidatePrivateKey(priv)
		if err != nil {
			return err
		}
		if pub != "" && pub != derivedPub {
			return errors.New("public key does not match private key")
		}
		pub = derivedPub
	} else {
		if err := ValidatePublicKey(pub); err != nil {
			return err
		}
	}

	ks.mu.Lock()
	defer ks.mu.Unlock()

	if persist {
		if ks.keyFilePath == "" {
			return errors.New("key file path is not configured")
		}
		if priv == "" {
			return errors.New("cannot persist key file without private key")
		}
		if err := writeKeyFileAtomic(ks.keyFilePath, persistedKeyFile{PublicKey: pub, PrivateKey: priv}); err != nil {
			return err
		}
		ks.persisted = true
	} else {
		ks.persisted = false
	}

	ks.pub = pub
	ks.priv = priv
	return nil
}

// Encrypt encrypts plaintext using the active age public key.
func (ks *KeyStore) Encrypt(plaintext string) (string, error) {
	ks.mu.RLock()
	pub := ks.pub
	ks.mu.RUnlock()
	if pub == "" {
		return "", errors.New("no age public key configured")
	}
	return EncryptArmor(plaintext, pub)
}

// Decrypt decrypts ciphertext using the active age private key in memory.
func (ks *KeyStore) Decrypt(ciphertext string) (string, error) {
	ks.mu.RLock()
	priv := ks.priv
	ks.mu.RUnlock()
	if priv == "" {
		return "", errors.New("age private key is locked or not configured")
	}
	return DecryptArmor(ciphertext, priv)
}

// Lock clears the private key from memory while retaining the public key for encryption.
func (ks *KeyStore) Lock() {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	ks.priv = ""
}

func writeKeyFileAtomic(path string, pf persistedKeyFile) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	b, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')

	tmp, err := os.CreateTemp(dir, "age-key-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp key file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, 0o600)
}
