package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sealing: settings.json, with the Spotify sign-in in it, is encrypted with a key kept in a file of its own, so that
// a copy of the one (a backup, a drive that is lost or imaged, a file pasted into a bug report) does not give the
// other. AES-256-GCM, with a key derived for a purpose from the key file's 32 bytes, so that a sealed settings file
// can't be passed off as something else. Deck reads the key at its start and needs no one there.
const (
	sealedMagic         = "DECK-SEALED-1"
	sealPurposeSettings = "settings"
)

func isSealed(b []byte) bool { return strings.HasPrefix(string(b), sealedMagic) }

// makeKeyFile writes a new random key, with the folder it's in when that isn't there; it never replaces a key.
func makeKeyFile(path string) error {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(hex.EncodeToString(key) + "\n")
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		dropFile(path)
		return fmt.Errorf("save key file %s: %w", path, err)
	}
	return nil
}

// readKey reads a key file, which must not be readable by anyone else.
func readKey(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("the key file: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() > 1024 {
		return nil, fmt.Errorf("%s isn't a regular key file with 64 hex digits", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("the key file %s can be read by others: chmod 600 it", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the key file: %w", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s isn't a key file made by SoDeck: 64 hex digits", path)
	}
	return key, nil
}

func sealCipher(key []byte, purpose string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, key, nil, "deck "+purpose, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// seal encrypts plain for a purpose and returns the text of the sealed file.
func seal(key []byte, purpose string, plain []byte) ([]byte, error) {
	gcm, err := sealCipher(key, purpose)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	enc := base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, []byte(sealedMagic+purpose)))
	out := make([]byte, 0, len(sealedMagic)+len(enc)+len(enc)/76+2)
	out = append(out, sealedMagic+"\n"...)
	for len(enc) > 76 {
		out = append(append(out, enc[:76]...), '\n')
		enc = enc[76:]
	}
	return append(append(out, enc...), '\n'), nil
}

// unseal opens what seal made. A wrong key, another purpose and a changed file all give the same answer.
func unseal(key []byte, purpose string, data []byte) ([]byte, error) {
	if !isSealed(data) {
		return nil, errors.New("not a sealed file")
	}
	gcm, err := sealCipher(key, purpose)
	if err != nil {
		return nil, err
	}
	body := strings.Join(strings.Fields(strings.TrimPrefix(string(data), sealedMagic)), "")
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil || len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("the sealed file is damaged")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(sealedMagic+purpose))
	if err != nil {
		return nil, errors.New("it can't be opened: the key isn't the one it was sealed with, or the file was changed")
	}
	return plain, nil
}
