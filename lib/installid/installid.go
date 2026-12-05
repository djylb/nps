// Package installid gives npc a stable install ID without sending anything
// that identifies the machine: each consumer gets an ID derived for its own
// context, so two servers or two launch sites cannot match their IDs.
//
// The root secret is the first available of: the install_id setting, the
// operating system's machine identifier, a random key kept in a state file.
// With none of them the feature is off and Derive returns "".
package installid

import (
	"crypto/hkdf"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/djylb/nps/lib/instancekey"
	"github.com/djylb/slogx"
)

var log = slogx.Module("client")

// Off as the install_id setting turns the feature off.
const Off = "off"

// Source is where the root secret came from.
type Source string

const (
	SourceOverride Source = "override" // the install_id setting
	SourceMachine  Source = "machine"  // the operating system's machine identifier
	SourceFile     Source = "file"     // a random key in a state file
	SourceNone     Source = "none"     // off
)

const (
	salt      = "npc-install-id-v1"
	filePurp  = "npc/install-id/v1"
	stateName = "install.key"
)

// Hooks, replaced by tests so that they do not depend on the host.
var (
	machineID = osMachineID
	stateDirs = defaultStateDirs
)

var (
	mu       sync.Mutex
	override string
	once     sync.Once
	loaded   bool // load ran; guarded by mu
	root     []byte
	source   = SourceNone
)

// Configure sets the install_id setting: "" keeps the automatic sources,
// Off turns the feature off, anything else is the root secret. It takes
// effect only before the first Derive; later calls are ignored.
func Configure(value string) {
	mu.Lock()
	defer mu.Unlock()
	value = strings.TrimSpace(value)
	if loaded {
		if value != override {
			log.Warn("install_id set after the install ID was in use: ignored until restart")
		}
		return
	}
	override = value
}

func load() {
	mu.Lock()
	ov := override
	loaded = true
	mu.Unlock()
	root, source = resolve(ov)
	log.Debug("install id", "source", string(source))
}

func resolve(ov string) ([]byte, Source) {
	switch {
	case strings.EqualFold(ov, Off):
		return nil, SourceNone
	case ov != "":
		return []byte(ov), SourceOverride
	}
	if id := machineID(); id != "" {
		return []byte(id), SourceMachine
	}
	for _, dir := range stateDirs() {
		if k := stateKey(dir); k != nil {
			return k, SourceFile
		}
	}
	return nil, SourceNone
}

// stateKey reads or creates the state file in dir; nil when it can do
// neither. Concurrent creators converge on the first file published.
func stateKey(dir string) []byte {
	if dir == "" {
		return nil
	}
	path := filepath.Join(dir, stateName)
	if _, err := os.Stat(path); err != nil {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			log.Debug("install id state dir unusable", "dir", dir, "err", err)
			return nil
		}
	}
	k, err := instancekey.LoadOrCreate(path)
	if err != nil {
		log.Debug("install id state file unusable", "path", path, "err", err)
		return nil
	}
	b, err := k.DeriveKey(filePurp, 32)
	if err != nil {
		return nil
	}
	return b
}

// defaultStateDirs are the directories tried for the state file, in order:
// the user's config directory, then the executable's directory.
func defaultStateDirs() []string {
	var dirs []string
	if d, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, filepath.Join(d, "npc"))
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	return dirs
}

// Kind reports where the root secret came from, for diagnostics.
func Kind() Source {
	once.Do(load)
	return source
}

// Derive returns the install ID for context, a lowercase UUID string
// (version 4 layout), or "" when the feature is off. The same install gives
// the same ID for the same context; contexts cannot be linked to each other.
func Derive(context string) string {
	once.Do(load)
	return derive(root, context)
}

func derive(secret []byte, context string) string {
	if len(secret) == 0 {
		return ""
	}
	b, err := hkdf.Key(sha256.New, secret, []byte(salt), context, 16)
	if err != nil {
		return ""
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// valid rejects empty, all-zero and placeholder machine identifiers.
func valid(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) < 8 {
		return false
	}
	for _, c := range strings.ToLower(id) {
		if c != '0' && c != '-' && c != 'f' {
			return true
		}
	}
	return false // all zeros or all ones
}
