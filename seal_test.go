package main

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sealLog collects what the log says for the rest of the test.
func sealLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

const secretSettings = `{"spotify": {"token": "SECRET-TOKEN", "key": "SECRET-KEY", "household": "Sonos_x"}, "artKey": "k"}`

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	plain := []byte(secretSettings)
	sealed, err := seal(key, sealPurposeSettings, plain)
	if err != nil {
		t.Fatal(err)
	}
	if !isSealed(sealed) || bytes.Contains(sealed, []byte("SECRET")) || bytes.Contains(sealed, []byte("spotify")) {
		t.Fatalf("not sealed: %s", sealed)
	}
	if got, err := unseal(key, sealPurposeSettings, sealed); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("unsealed: %q, %v", got, err)
	}
	if again, _ := seal(key, sealPurposeSettings, plain); bytes.Equal(again, sealed) {
		t.Error("two seals of one text are the same: the nonce isn't new")
	}
	other := bytes.Repeat([]byte{8}, 32)
	damaged := bytes.Replace(sealed, []byte("\n"), []byte("\nA"), 1) // a changed byte in the body
	for name, tc := range map[string]struct {
		key     []byte
		purpose string
		data    []byte
	}{
		"another key":     {other, sealPurposeSettings, sealed},
		"another purpose": {key, "else", sealed},
		"a changed body":  {key, sealPurposeSettings, damaged},
		"cut short":       {key, sealPurposeSettings, sealed[:len(sealedMagic)+10]},
		"not sealed":      {key, sealPurposeSettings, plain},
	} {
		if got, err := unseal(tc.key, tc.purpose, tc.data); err == nil {
			t.Errorf("%s: opened as %q", name, got)
		}
	}
}

func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys", "deck", "seal.key") // folders that aren't there yet
	if err := makeKeyFile(path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file: %v, %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("its folder: %v, %v", fi, err)
	}
	first := readFile(t, path)
	if err := makeKeyFile(path); !errors.Is(err, fs.ErrExist) || !bytes.Equal(readFile(t, path), first) {
		t.Errorf("a key was replaced: %v", err)
	}
	if key, err := readKey(path); err != nil || len(key) != 32 {
		t.Errorf("readKey: %d bytes, %v", len(key), err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(path); err == nil || !strings.Contains(err.Error(), "can be read by others") {
		t.Errorf("a key others can read: %v", err)
	}
	bad := filepath.Join(dir, "bad.key")
	for _, content := range []string{"", "not hex\n", strings.Repeat("ab", 31) + "\n"} {
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readKey(bad); err == nil {
			t.Errorf("%q was taken as a key", content)
		}
	}
	if _, err := readKey(filepath.Join(dir, "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing key file: %v", err)
	}
}

func TestSettingsStayPlainIfKeyCannotBeFlushed(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(name, []byte(secretSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	syncErr := errors.New("couldn't flush the key directory")
	was := syncDir
	syncDir = func(dir string) error {
		if dir == keyDir {
			return syncErr
		}
		return was(dir)
	}
	t.Cleanup(func() { syncDir = was })
	key := filepath.Join(keyDir, "seal.key")
	if _, err := openStore(dir, key); !errors.Is(err, syncErr) {
		t.Errorf("startup should report the key failure: %v", err)
	}
	if got := readFile(t, name); string(got) != secretSettings {
		t.Error("settings were replaced before the key was durable")
	}
}

// TestSettingsSealed: what is saved is sealed, the key is made beside it, and a start reads it back.
func TestSettingsSealed(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "seal.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the key beside the settings: %v, %v", fi, err)
	}
	if err := st.update(func(s *settings) { s.Spotify = &spotifyLogin{Token: "SECRET-TOKEN", Key: "SECRET-KEY"}; s.ArtKey = "k" }); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "settings.json")
	b := readFile(t, name)
	if !isSealed(b) || bytes.Contains(b, []byte("SECRET")) {
		t.Errorf("settings.json isn't sealed: %s", b)
	}
	if fi, err := os.Stat(name); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("settings.json: %v, %v", fi, err)
	}
	again, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if s := again.get(); s.Spotify == nil || s.Spotify.Token != "SECRET-TOKEN" || s.Spotify.Key != "SECRET-KEY" || s.ArtKey != "k" {
		t.Errorf("read again: %+v", s)
	}
}

// TestSettingsFromBefore: settings 2.x left as plain JSON are read, and sealed at the start, not at the next change.
func TestSettingsFromBefore(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(name, []byte(secretSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := sealLog(t)
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if s := st.get(); s.Spotify == nil || s.Spotify.Token != "SECRET-TOKEN" || s.ArtKey != "k" {
		t.Errorf("read: %+v", s)
	}
	if b := readFile(t, name); !isSealed(b) || bytes.Contains(b, []byte("SECRET")) {
		t.Errorf("still plain: %s", b)
	}
	if _, err := os.Stat(name + ".bad"); err == nil {
		t.Error("set aside")
	}
	if !strings.Contains(buf.String(), "is sealed now") {
		t.Errorf("log: %q", buf.String())
	}
	if again, err := openStore(dir, ""); err != nil || again.get().Spotify == nil || again.get().Spotify.Token != "SECRET-TOKEN" {
		t.Errorf("after it: %v", err)
	}
}

// TestSettingsFromBeforeKeptWhereItCantBeSealed: a folder that can't be written leaves them as they were, said in the log.
func TestSettingsFromBeforeKeptWhereItCantBeSealed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(name, []byte(secretSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := makeKeyFile(filepath.Join(dir, "seal.key")); err != nil { // the key is there; the folder is closed
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	buf := sealLog(t)
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, name)) != secretSettings || st.get().Spotify == nil || !strings.Contains(buf.String(), "couldn't be sealed") {
		t.Errorf("settings changed or lost; log %q", buf.String())
	}
}

// TestSealedWithoutItsKey: the key is gone: Deck starts with the defaults, keeps the sealed file as settings.json.bad,
// makes no new key at the start, and the old key with the old file brings the sign-in back.
func TestSealedWithoutItsKey(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.update(func(s *settings) { s.Spotify = &spotifyLogin{Token: "SECRET-TOKEN"} }); err != nil {
		t.Fatal(err)
	}
	keyName, name := filepath.Join(dir, "seal.key"), filepath.Join(dir, "settings.json")
	oldKey, sealed := readFile(t, keyName), readFile(t, name)
	if err := os.Remove(keyName); err != nil {
		t.Fatal(err)
	}
	buf := sealLog(t)
	st, err = openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if s := st.get(); s.Spotify != nil {
		t.Errorf("not the defaults: %+v", s)
	}
	if !bytes.Equal(readFile(t, name+".bad"), sealed) || !strings.Contains(buf.String(), "set aside") || !strings.Contains(buf.String(), "isn't there") {
		t.Errorf("set aside as %q; log %q", readFile(t, name+".bad"), buf.String())
	}
	if _, err := os.Stat(keyName); err == nil {
		t.Error("a new key was made at the start; it would not open the file kept")
	}
	if err := st.update(func(s *settings) { s.ArtKey = "n" }); err != nil { // the next change makes the key it needs
		t.Fatal(err)
	}
	if _, err := os.Stat(keyName); err != nil {
		t.Errorf("no key after a change: %v", err)
	}
	// The old key and the old file back: the sign-in is there again.
	if err := os.WriteFile(keyName, oldKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	if back, err := openStore(dir, ""); err != nil || back.get().Spotify == nil || back.get().Spotify.Token != "SECRET-TOKEN" {
		t.Errorf("restored: %v", err)
	}
}

// TestSealedWithAnotherKeyOrDamaged: a key that isn't its key, and a file that was changed, are set aside too.
func TestSealedWithAnotherKeyOrDamaged(t *testing.T) {
	for _, how := range []string{"another key", "damaged"} {
		dir := t.TempDir()
		st, err := openStore(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.update(func(s *settings) { s.Spotify = &spotifyLogin{Token: "SECRET-TOKEN"} }); err != nil {
			t.Fatal(err)
		}
		keyName, name := filepath.Join(dir, "seal.key"), filepath.Join(dir, "settings.json")
		switch how {
		case "another key":
			if err := os.Remove(keyName); err != nil || makeKeyFile(keyName) != nil {
				t.Fatal("couldn't swap the key")
			}
		case "damaged":
			b := readFile(t, name)
			b[len(sealedMagic)+5] ^= 1 // a character of the body, still base64 or not: either way it can't open
			if err := os.WriteFile(name, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		buf := sealLog(t)
		again, err := openStore(dir, "")
		log.SetOutput(os.Stderr)
		if err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		if _, err := os.Stat(name + ".bad"); err != nil || again.get().Spotify != nil || !strings.Contains(buf.String(), "set aside") {
			t.Errorf("%s: set aside: %v; settings %+v; log %q", how, err, again.get(), buf.String())
		}
	}
}

// TestKeyOthersCanRead: a key file others can read keeps Deck from starting, and nothing is touched.
func TestKeyOthersCanRead(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.update(func(s *settings) { s.ArtKey = "k" }); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "settings.json")
	before := readFile(t, name)
	if err := os.Chmod(filepath.Join(dir, "seal.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir, ""); err == nil || !strings.Contains(err.Error(), "can be read by others") {
		t.Errorf("a key others can read: %v", err)
	}
	if !bytes.Equal(readFile(t, name), before) {
		t.Error("settings.json changed")
	}
	if _, err := os.Stat(name + ".bad"); err == nil {
		t.Error("set aside for a key file's mode")
	}
}

// TestKeyElsewhere: -seal puts the key outside the data folder, and the data folder alone doesn't open.
func TestKeyElsewhere(t *testing.T) {
	dir, keys := t.TempDir(), filepath.Join(t.TempDir(), "etc", "deck", "seal.key")
	st, err := openStore(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.update(func(s *settings) { s.Spotify = &spotifyLogin{Token: "SECRET-TOKEN"} }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keys); err != nil {
		t.Fatalf("no key where -seal says: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seal.key")); err == nil {
		t.Error("a key in the data folder too")
	}
	if again, err := openStore(dir, keys); err != nil || again.get().Spotify == nil || again.get().Spotify.Token != "SECRET-TOKEN" {
		t.Errorf("with the key: %v", err)
	}
	sealLog(t)
	if alone, err := openStore(dir, ""); err != nil || alone.get().Spotify != nil {
		t.Errorf("the data folder alone gave the sign-in away: %v", err)
	}
}

// TestSetAsideKeepsTheOlder: a settings.json.bad is never replaced by a later one, as it may be the sealed file to put
// back with its key: the next is .bad.2, then .bad.3.
func TestSetAsideKeepsTheOlder(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "settings.json")
	sealLog(t)
	for i, bad := range []string{"first", "second", "third"} {
		if err := os.WriteFile(name, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openStore(dir, ""); err != nil {
			t.Fatalf("%s: %v", bad, err)
		}
		suffix := []string{".bad", ".bad.2", ".bad.3"}[i]
		if got := readFile(t, name+suffix); string(got) != bad {
			t.Errorf("%s holds %q, want %q", name+suffix, got, bad)
		}
	}
	if got := readFile(t, name+".bad"); string(got) != "first" {
		t.Errorf("the first one was replaced: %q", got)
	}
}
