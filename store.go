package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
)

// Deck's own data, outside the program: the settings that are the household's, not a device's, with the logo
// (logo.go) and the favorites (localfav.go), in a folder given at start (-data). A new build, or the move to the
// router, keeps them.

// settings are kept in settings.json in the data folder, sealed (seal.go). (Its logo's name and Show or Hide, from
// before, are left out when it's read, and gone when it's written next.)
type settings struct {
	Spotify *serviceLogin `json:"spotify,omitempty"` // Deck's sign-ins to the music services, the household's
	Qobuz   *serviceLogin `json:"qobuz,omitempty"`   // (see service.go)
	ArtKey  string        `json:"artKey,omitempty"`  // signs the cover addresses in Deck's pages (artPath)
	// Household is Deck's own household, for a service it signs in to with no speaker (musicService.ownHousehold)
	Household string `json:"household,omitempty"`
}

// login is where s keeps the sign-in of the service slug names.
func (s *settings) login(slug string) **serviceLogin {
	if slug == "qobuz" {
		return &s.Qobuz
	}
	return &s.Spotify
}

// store is the data folder and the settings in it.
type store struct {
	dir     string
	local   *localFavs // Deck's own favorites, in the folder too
	keyFile string     // the key that seals the settings: seal.key in dir, or where -seal says
	key     []byte     // read from keyFile, once there is one (under mu, after the start)
	mu      sync.RWMutex
	s       settings
}

// openStore makes the folder when it isn't there, reads the settings (a missing settings file is the defaults) and
// reads Deck's own favorites (openLocal). The settings are sealed with the key in keyFile ("" for seal.key in the
// folder), a key made when there is none and the settings aren't sealed already; settings from before the sealing are
// read as they are and sealed at once. A settings file that isn't one, as an empty one a power cut left, or a sealed one whose key is gone
// or isn't its key, doesn't keep Deck from starting: it's set aside as settings.json.bad, said in the log, and the
// defaults serve (a service is to be linked again, or the key put back and the file renamed). A key that can't be used
// as it is, as one others can read, does keep it: that's for its owner to put right.
func openStore(dir, keyFile string) (*store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &store{dir: dir, keyFile: cmp.Or(keyFile, filepath.Join(dir, "seal.key"))}
	name := filepath.Join(dir, "settings.json")
	b, err := os.ReadFile(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = st.ensureKey()
	case err != nil:
		return nil, err
	case isSealed(b):
		err = st.openSealed(name, b)
	default:
		err = st.openPlain(name, b)
	}
	if err != nil {
		return nil, err
	}
	if st.local, err = openLocal(dir); err != nil {
		return nil, err
	}
	return st, nil
}

// setAside keeps a settings file that can't be used as settings.json.bad, and Deck starts with the defaults.
func (st *store) setAside(name string, why any) error {
	st.s = settings{} // whatever of it was read
	return setAside(name, why)
}

// setAside keeps the file name, which can't be used, as name.bad. A .bad there already is never replaced, as it may be
// the one to put back, settings with their key: the next is .bad.2, then .bad.3.
func setAside(name string, why any) error {
	to := name + ".bad"
	for n := 2; ; n++ {
		if _, err := os.Lstat(to); err != nil {
			break
		}
		to = name + ".bad." + strconv.Itoa(n)
	}
	log.Printf("%s: %v; set aside as %s, starting without it", name, why, filepath.Base(to))
	return os.Rename(name, to) // else it would be read again, and fail again, at every start
}

// openSealed reads settings that are sealed. Its key is never made here: a new one wouldn't open it.
func (st *store) openSealed(name string, b []byte) error {
	key, err := readKey(st.keyFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return st.setAside(name, fmt.Errorf("it is sealed, and its key file %s isn't there", st.keyFile))
	case err != nil:
		return err
	}
	st.key = key
	plain, err := unseal(key, sealPurposeSettings, b)
	if err != nil {
		return st.setAside(name, err)
	}
	if err := json.Unmarshal(plain, &st.s); err != nil {
		return st.setAside(name, err)
	}
	return nil
}

// openPlain reads settings that aren't sealed, as 2.x kept them, and seals them. Where that can't be done they stay
// as they are, said in the log, and the next change tries again.
func (st *store) openPlain(name string, b []byte) error {
	if err := st.ensureKey(); err != nil {
		return err
	}
	if err := json.Unmarshal(b, &st.s); err != nil {
		return st.setAside(name, err)
	}
	if err := st.write(st.s); err != nil {
		log.Printf("%s: couldn't be sealed: %v; it stays as it is", name, err)
		return nil
	}
	log.Printf("%s is sealed now", name)
	return nil
}

// ensureKey reads the key, and makes the key file first when there is none.
func (st *store) ensureKey() error {
	if st.key != nil {
		return nil
	}
	if _, err := os.Stat(st.keyFile); errors.Is(err, fs.ErrNotExist) {
		if err := makeKeyFile(st.keyFile); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		log.Printf("made %s, the key that seals the settings", st.keyFile)
	}
	key, err := readKey(st.keyFile)
	if err != nil {
		return err
	}
	st.key = key
	return nil
}

func (st *store) get() settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.s
}

// update changes the settings with f and writes them, whole or not at all.
func (st *store) update(f func(*settings)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	f(&s)
	if err := st.write(s); err != nil {
		return err
	}
	st.s = s
	return nil
}

// write seals s and puts it on the drive, whole or not at all. The caller has mu, or is the start.
func (st *store) write(s settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := st.ensureKey(); err != nil {
		return err
	}
	sealed, err := seal(st.key, sealPurposeSettings, b)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(st.dir, "settings.json"), sealed)
}

// writeFile keeps b as name (writeTo), flushed: the settings, the logo.
func writeFile(name string, b []byte) error { return writeTo(name, b, true) }

// writeTo writes b to name by way of a file beside it, so a crash leaves the old one or the new one, never half.
// With flush, it's on the drive before it takes the name, so a power cut right after can't
// leave the name with an empty file; then the folder is flushed too, so the name itself outlasts one. Where that last
// flush fails, the save still stands and the log says so: the new file is in place, but a power cut right then could
// bring back the one before. A cover's copy goes without: it's fetched again, and the flushes would take time.
func writeTo(name string, b []byte, flush bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer dropFile(tmp.Name()) // gone already once renamed
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if flush {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), name); err != nil || !flush {
		return err
	}
	// It has its name now: saved, whatever comes of the folder's flush. One that fails is said, not returned, or the
	// caller would keep the value before while the drive, and the next start, have the new one.
	if err := syncDir(filepath.Dir(name)); err != nil {
		log.Printf("%s is saved, but its folder couldn't be flushed to the drive: %v", name, err)
	}
	return nil
}

// syncDir has a folder's names on the drive: a file just renamed in it stays so after a power cut. A drive whose
// file system can't do that for a folder isn't an error: the rename is as safe as that drive makes it. A variable, as
// a test has it fail.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return err
}

// dropFile removes a file that's no longer needed, saying in the log when it can't: one left behind takes room, but
// the logo shown doesn't change.
func dropFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print(err) // remove <path>: why
	}
}
