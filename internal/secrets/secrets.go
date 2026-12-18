// Package secrets keeps credentials encrypted at rest and hands them to builds without anyone reading them back.
//
// Values are encrypted with Windows DPAPI under the signed-in user's key, plus an entropy value made from a
// random per-install salt kept next to the database. A copied database is useless without both that salt file and
// the same Windows account. The dashboard can add, replace and delete a credential but never shows its value;
// builds receive only the credentials their project names, as environment variables, and every value is masked
// in job logs.
package secrets

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

// NamePattern is what a credential name must look like: it doubles as the environment variable name.
var NamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

// ErrNotFound is returned when a credential does not exist.
var ErrNotFound = errors.New("credential not found")

// Kind is a category of credential. Pickers in the dashboard offer credentials of the kind a field needs first.
type Kind struct {
	ID          string
	Label       string
	Description string
	// DefaultName is the name suggested for a new credential of this kind.
	DefaultName string
}

// Kind ids the core relies on.
const (
	KindItchButler  = "itch-butler"
	KindWebhook     = "webhook"
	KindGitHubToken = "github-token"
	KindSteamLogin  = "steam-login"
	KindSigning     = "signing"
	KindOther       = "other"
)

// Kinds lists the credential categories, in the order the dashboard shows them.
var Kinds = []Kind{
	{KindItchButler, "Itch.io butler key", "API key butler uploads with (itch.io > Settings > API keys).", "ITCH_API_KEY"},
	{KindWebhook, "Webhook for updates", "Discord webhook URL that build updates are posted to, like https://discord.com/api/webhooks/123/abc. In Discord: channel settings > Integrations > Webhooks > Copy Webhook URL.", "DISCORD_WEBHOOK"},
	{KindGitHubToken, "GitHub token", "Access token for cloning private repositories over HTTPS.", "GITHUB_TOKEN"},
	{KindSteamLogin, "Steam build account", "Password of the Steam account steamcmd signs in with.", "STEAM_PASSWORD"},
	{KindSigning, "Signing password", "Keystore or certificate password for signed builds.", "KEYSTORE_PASSWORD"},
	{KindOther, "Other", "Any other secret a build or script needs.", "SECRET"},
}

// LookupKind returns a kind by id; unknown ids are Other.
func LookupKind(id string) Kind {
	for _, k := range Kinds {
		if k.ID == id {
			return k
		}
	}
	return Kinds[len(Kinds)-1]
}

// Meta is everything about a credential except its value.
type Meta struct {
	Name        string
	Kind        string
	Description string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Storage persists encrypted blobs. The store package implements it.
type Storage interface {
	PutCredential(name, kind, description string, blob []byte, now time.Time) error
	GetCredential(name string) ([]byte, bool, error)
	ListCredentials() ([]Meta, error)
	DeleteCredential(name string) error
}

// Protector encrypts and decrypts values.
type Protector interface {
	Protect(plain []byte) ([]byte, error)
	Unprotect(blob []byte) ([]byte, error)
}

// Vault is the credential store.
type Vault struct {
	storage Storage
	prot    Protector
}

// Open returns a vault that keeps its salt in dataDir.
func Open(storage Storage, dataDir string) (*Vault, error) {
	salt, err := loadSalt(filepath.Join(dataDir, "vault.salt"))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("BlondieBuilder/credentials/v1"), salt...))
	prot, err := newProtector(sum[:], dataDir)
	if err != nil {
		return nil, err
	}
	return &Vault{storage: storage, prot: prot}, nil
}

// New returns a vault with an explicit protector (tests).
func New(storage Storage, prot Protector) *Vault { return &Vault{storage: storage, prot: prot} }

// Set adds or replaces a credential. An empty value keeps the existing value and only changes the kind and
// description.
func (v *Vault) Set(name, kind, description, value string) error {
	kind = LookupKind(kind).ID
	if !NamePattern.MatchString(name) {
		return fmt.Errorf("name %q must be 2-64 characters of A-Z, 0-9 and _, starting with a letter", name)
	}
	var blob []byte
	if value == "" {
		old, ok, err := v.storage.GetCredential(name)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("a new credential needs a value")
		}
		blob = old
	} else {
		var err error
		if blob, err = v.prot.Protect([]byte(value)); err != nil {
			return fmt.Errorf("encrypt: %w", err)
		}
	}
	return v.storage.PutCredential(name, kind, description, blob, time.Now())
}

// List returns every credential's name and description, sorted by name. Values are never returned.
func (v *Vault) List() ([]Meta, error) {
	list, err := v.storage.ListCredentials()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, err
}

// Group is the credentials of one kind.
type Group struct {
	Kind  Kind
	Items []Meta
}

// Grouped returns credentials grouped by kind, in Kinds order, with the preferred kind first and empty groups left
// out. Pickers use it so the credential a field needs is at the top.
func Grouped(list []Meta, prefer string) []Group {
	var out []Group
	add := func(k Kind) {
		var g Group
		g.Kind = k
		for _, m := range list {
			if LookupKind(m.Kind).ID == k.ID {
				g.Items = append(g.Items, m)
			}
		}
		if len(g.Items) > 0 {
			out = append(out, g)
		}
	}
	if prefer != "" {
		add(LookupKind(prefer))
	}
	for _, k := range Kinds {
		if k.ID != LookupKind(prefer).ID || prefer == "" {
			add(k)
		}
	}
	return out
}

// SuggestName returns the kind's default name, numbered when taken (ITCH_API_KEY, ITCH_API_KEY_2, ...).
func SuggestName(list []Meta, kind string) string {
	base := LookupKind(kind).DefaultName
	taken := map[string]bool{}
	for _, m := range list {
		taken[m.Name] = true
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s_%d", base, i); !taken[n] {
			return n
		}
	}
}

// Has reports whether a credential exists.
func (v *Vault) Has(name string) bool {
	_, ok, err := v.storage.GetCredential(name)
	return ok && err == nil
}

// Delete removes a credential.
func (v *Vault) Delete(name string) error { return v.storage.DeleteCredential(name) }

// Resolved is a set of decrypted credentials for one process. Only the runner sees it.
type Resolved struct {
	Env    []string // NAME=value
	Values []string // for masking
}

// Resolve decrypts the named credentials. A missing credential is an error naming it.
func (v *Vault) Resolve(names []string) (Resolved, error) {
	var out Resolved
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		val, err := v.Value(n)
		if err != nil {
			return Resolved{}, err
		}
		out.Env = append(out.Env, n+"="+val)
		out.Values = append(out.Values, val)
	}
	return out, nil
}

// Value decrypts one credential. Only core code that hands values to processes or HTTP calls may use it.
func (v *Vault) Value(name string) (string, error) {
	blob, ok, err := v.storage.GetCredential(name)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	plain, err := v.prot.Unprotect(blob)
	if err != nil {
		return "", fmt.Errorf("decrypt %s: %w", name, err)
	}
	return string(plain), nil
}

func loadSalt(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	b = make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return b, os.WriteFile(path, b, 0o600)
}
