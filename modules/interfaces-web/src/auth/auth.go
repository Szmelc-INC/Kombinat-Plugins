// Package auth keeps one-time login codes and browser sessions as files named
// by the SHA-256 of the secret, so the data directory never holds a usable one.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Store is one directory of secrets with a common lifetime.
type Store struct {
	Dir string
	TTL time.Duration
}

var secretRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s Store) path(secret string) (string, bool) {
	if !secretRe.MatchString(secret) {
		return "", false
	}
	sum := sha256.Sum256([]byte(secret))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:])), true
}

// New mints a secret and drops the expired ones.
func (s Store) New() (string, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	s.purge()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	secret := hex.EncodeToString(b)
	p, _ := s.path(secret)
	return secret, os.WriteFile(p, nil, 0o600)
}

// Valid reports whether secret exists and has not expired.
func (s Store) Valid(secret string) bool {
	p, ok := s.path(secret)
	if !ok {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) < s.TTL
}

// Take consumes secret; of two concurrent calls only one succeeds.
func (s Store) Take(secret string) bool {
	if !s.Valid(secret) {
		return false
	}
	p, _ := s.path(secret)
	return os.Remove(p) == nil
}

// Drop forgets secret.
func (s Store) Drop(secret string) error {
	p, ok := s.path(secret)
	if !ok {
		return nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s Store) purge() {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) >= s.TTL {
			_ = os.Remove(filepath.Join(s.Dir, e.Name()))
		}
	}
}
