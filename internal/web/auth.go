package web

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Requests from this PC need no sign-in: your Windows session already is one. Requests from other devices (the
// dashboard listening on your tailnet, for phone playtests) need the dashboard password set in Settings. With no
// password set, other devices are refused outright.

const (
	sessionCookie = "bb_session"
	sessionLife   = 30 * 24 * time.Hour
	pbkdf2Iter    = 210_000
)

// HashPassword returns a salted PBKDF2-SHA256 hash string.
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iter, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

// CheckPassword compares a password with a hash from HashPassword.
func CheckPassword(pw, hash string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	salt, err1 := hex.DecodeString(parts[2])
	want, err2 := hex.DecodeString(parts[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	v, ok := s.sessions.Load(c.Value)
	if !ok {
		return false
	}
	if time.Now().After(v.(time.Time)) {
		s.sessions.Delete(c.Value)
		return false
	}
	return true
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "login", "Sign in", "", map[string]any{
		"HasPassword": s.Store.Setting("auth.passwordHash", "") != "",
	})
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	hash := s.Store.Setting("auth.passwordHash", "")
	if hash == "" || !CheckPassword(r.FormValue("password"), hash) {
		time.Sleep(time.Second) // slow down guessing
		redirect(w, r, "/login?err="+url.QueryEscape("Wrong password"), "")
		return
	}
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	s.sessions.Store(token, time.Now().Add(sessionLife))
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLife.Seconds())})
	s.Store.Audit(actor(r), "sign in", 0, "")
	redirect(w, r, "/", "")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.Delete(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	redirect(w, r, "/login", "")
}

func urlEscape(s string) string { return url.QueryEscape(s) }
