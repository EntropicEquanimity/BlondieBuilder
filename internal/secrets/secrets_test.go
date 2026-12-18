package secrets

import (
	"bytes"
	"testing"
	"time"
)

type memStorage struct {
	m map[string]Meta
	b map[string][]byte
}

func newMem() *memStorage { return &memStorage{m: map[string]Meta{}, b: map[string][]byte{}} }

func (s *memStorage) PutCredential(name, kind, desc string, blob []byte, now time.Time) error {
	meta := s.m[name]
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.Name, meta.Kind, meta.Description, meta.UpdatedAt = name, kind, desc, now
	s.m[name], s.b[name] = meta, blob
	return nil
}
func (s *memStorage) GetCredential(name string) ([]byte, bool, error) {
	b, ok := s.b[name]
	return b, ok, nil
}
func (s *memStorage) ListCredentials() ([]Meta, error) {
	var out []Meta
	for _, m := range s.m {
		out = append(out, m)
	}
	return out, nil
}
func (s *memStorage) DeleteCredential(name string) error {
	delete(s.m, name)
	delete(s.b, name)
	return nil
}

func TestVaultRoundTripAndEncryption(t *testing.T) {
	mem := newMem()
	v, err := Open(mem, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Set("ITCH_API_KEY", KindItchButler, "butler key", "super-secret-value"); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(mem.b["ITCH_API_KEY"], []byte("super-secret-value")) {
		t.Fatal("value stored in plain text")
	}
	got, err := v.Resolve([]string{"ITCH_API_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Env) != 1 || got.Env[0] != "ITCH_API_KEY=super-secret-value" {
		t.Fatalf("env = %v", got.Env)
	}
	// An empty value keeps the old value and changes only the description.
	if err := v.Set("ITCH_API_KEY", KindItchButler, "new note", ""); err != nil {
		t.Fatal(err)
	}
	if val, _ := v.Value("ITCH_API_KEY"); val != "super-secret-value" {
		t.Fatalf("value after description change = %q", val)
	}
	if _, err := v.Resolve([]string{"MISSING_ONE"}); err == nil {
		t.Fatal("missing credential resolved")
	}
}

func TestVaultRejectsBadNames(t *testing.T) {
	v, _ := Open(newMem(), t.TempDir())
	for _, n := range []string{"", "a", "lower_case", "1STARTS", "HAS-DASH", "SPACE NAME"} {
		if err := v.Set(n, "", "", "x"); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
}

func TestDifferentSaltCannotDecrypt(t *testing.T) {
	mem := newMem()
	a, _ := Open(mem, t.TempDir())
	if err := a.Set("TOKEN", "", "", "value"); err != nil {
		t.Fatal(err)
	}
	b, _ := Open(mem, t.TempDir()) // same database, different install salt
	if _, err := b.Value("TOKEN"); err == nil {
		t.Fatal("decrypted with another install's salt")
	}
}

func TestGroupedAndSuggestedNames(t *testing.T) {
	list := []Meta{{Name: "GITHUB_TOKEN", Kind: KindGitHubToken}, {Name: "ITCH_API_KEY", Kind: KindItchButler}, {Name: "X", Kind: "made-up"}}
	g := Grouped(list, KindItchButler)
	if len(g) != 3 || g[0].Kind.ID != KindItchButler || g[2].Kind.ID != KindOther {
		t.Fatalf("groups = %+v", g)
	}
	if n := SuggestName(list, KindItchButler); n != "ITCH_API_KEY_2" {
		t.Fatalf("suggested %s", n)
	}
	if n := SuggestName(list, KindWebhook); n != "DISCORD_WEBHOOK" {
		t.Fatalf("suggested %s", n)
	}
}
