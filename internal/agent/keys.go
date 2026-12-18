package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// CLIAgent is the name of the key the command line on this PC uses.
const CLIAgent = "cli"

// CLIKeyFile is where that key is kept, in the data folder (readable only by you).
const CLIKeyFile = "cli.key"

var agentNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

// NewKey makes a random API key. Only its hash is stored; the key is shown once.
func NewKey() (key, hash, prefix string) {
	b := make([]byte, 32)
	rand.Read(b)
	key = "bbk_" + base64.RawURLEncoding.EncodeToString(b)
	return key, Hash(key), key[:10]
}

// Hash is how a key is stored and looked up.
func Hash(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:])
}

// CreateKey makes a key for a named agent and returns it (the only time it can be seen).
func CreateKey(st *store.Store, name string) (string, error) {
	name = strings.TrimSpace(name)
	if !agentNameRe.MatchString(name) {
		return "", errors.New("agent names are 1-40 letters, digits, spaces, dots, dashes or underscores")
	}
	key, hash, prefix := NewKey()
	if err := st.AddAgentKey(name, hash, prefix); err != nil {
		return "", err
	}
	return key, nil
}

// EnsureCLIKey makes sure the command line on this PC has a working key in dataDir/cli.key.
func EnsureCLIKey(st *store.Store, dataDir string) error {
	path := filepath.Join(dataDir, CLIKeyFile)
	if b, err := os.ReadFile(path); err == nil {
		if h, ok := st.AgentKeyHashByName(CLIAgent); ok && h == Hash(string(b)) {
			return nil
		}
	}
	st.DeleteAgentKeyByName(CLIAgent)
	key, hash, prefix := NewKey()
	if err := st.AddAgentKey(CLIAgent, hash, prefix); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(key), 0o600)
}

// Authenticate returns the agent name for a key.
func Authenticate(st *store.Store, key string) (string, bool) {
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "bbk_") {
		return "", false
	}
	k, ok := st.AgentByHash(Hash(key))
	return k.Name, ok
}
