package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// The dashboard's text is written in English in the templates and looked up in a catalog per language
// (locales/<code>.json, English text -> translation). A string missing from a catalog shows in English, so adding a
// language is one JSON file plus a line in Languages.

//go:embed locales/*.json
var localeFS embed.FS

// Language is one dashboard language.
type Language struct {
	Code string
	Name string // in its own language
}

// Languages are the dashboard languages, in menu order. The first is the default.
var Languages = []Language{
	{"en", "English"},
	{"zh-TW", "繁體中文"},
}

const langCookie = "bb_lang"

var catalogs = map[string]map[string]string{}

func init() {
	for _, l := range Languages[1:] {
		b, err := localeFS.ReadFile("locales/" + l.Code + ".json")
		if err != nil {
			panic(fmt.Sprintf("missing locale %s: %v", l.Code, err))
		}
		c := map[string]string{}
		if err := json.Unmarshal(b, &c); err != nil {
			panic(fmt.Sprintf("bad locale %s: %v", l.Code, err))
		}
		catalogs[l.Code] = c
	}
}

// T translates English text into lang. "Prefix: detail" falls back to translating just the prefix, so messages
// that end in a name ("Saved: ITCH_API_KEY") still translate.
func T(lang, s string) string {
	c := catalogs[lang]
	if c == nil || s == "" {
		return s
	}
	if v, ok := c[s]; ok && v != "" {
		return v
	}
	if i := strings.Index(s, ": "); i > 0 {
		if v, ok := c[s[:i]]; ok && v != "" {
			return v + ": " + s[i+2:]
		}
	}
	return s
}

// lang picks the request's language: the cookie set by the language menu, else the browser's preference.
func (s *Server) lang(r *http.Request) string {
	if c, err := r.Cookie(langCookie); err == nil {
		for _, l := range Languages {
			if l.Code == c.Value {
				return l.Code
			}
		}
	}
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "zh") {
		return "zh-TW"
	}
	return Languages[0].Code
}

// setLang is the language menu: remember the choice and go back to the page.
func (s *Server) setLang(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("l")
	for _, l := range Languages {
		if l.Code == code {
			http.SetCookie(w, &http.Cookie{Name: langCookie, Value: code, Path: "/", MaxAge: 365 * 24 * 3600,
				SameSite: http.SameSiteLaxMode, HttpOnly: true})
		}
	}
	back(w, r)
}

// catalogJS is the current language's catalog for the page's JavaScript.
func catalogJS(lang string) template.JS {
	b, _ := json.Marshal(catalogs[lang])
	if len(b) == 0 || string(b) == "null" {
		b = []byte("{}")
	}
	return template.JS(b)
}

// funcsFor returns the template functions for one language.
func funcsFor(lang string) template.FuncMap {
	fm := template.FuncMap{}
	for k, v := range funcs {
		fm[k] = v
	}
	tr := func(s string) string { return T(lang, s) }
	fm["t"] = tr
	fm["lang"] = func() string { return lang }
	fm["since"] = func(v any) string {
		var t time.Time
		switch x := v.(type) {
		case time.Time:
			t = x
		case *time.Time:
			if x == nil {
				return tr("never")
			}
			t = *x
		default:
			return ""
		}
		if t.IsZero() {
			return tr("never")
		}
		d := time.Since(t)
		switch {
		case d < time.Minute:
			return tr("just now")
		case d < time.Hour:
			return fmt.Sprintf(tr("%d min ago"), int(d.Minutes()))
		case d < 48*time.Hour:
			return fmt.Sprintf(tr("%d h ago"), int(d.Hours()))
		default:
			return fmt.Sprintf(tr("%d days ago"), int(d.Hours()/24))
		}
	}
	fm["stateLabel"] = func(s model.JobState) string { return tr(stateLabel(s)) }
	fm["kindLabel"] = func(k engine.BuildKind) string {
		if info, ok := engine.LookupKind(k); ok {
			return tr(info.Label)
		}
		return string(k)
	}
	fm["modeLabel"] = func(m string) string { return tr(modeLabel(m)) }
	fm["stage"] = func(name string) string { return stageName(lang, name) }
	fm["when"] = func(t model.AutomationTrigger) string { return whenText(lang, t) }
	return fm
}

// stageName translates a stored stage name such as "Build: windows (Release)" or "Test: EditMode".
func stageName(lang, name string) string {
	head, rest, found := strings.Cut(name, ": ")
	if !found {
		return T(lang, name)
	}
	if head == "Build" {
		if target, kind, ok := strings.Cut(rest, " ("); ok {
			rest = target + " (" + T(lang, strings.TrimSuffix(kind, ")")) + ")"
		}
	}
	return T(lang, head) + ": " + rest
}

func stateLabel(s model.JobState) string {
	switch s {
	case model.Succeeded:
		return "Success"
	case model.Unstable:
		return "Unstable"
	case model.Failed:
		return "Failed"
	case model.Running:
		return "Running"
	case model.Queued:
		return "Queued"
	case model.Cancelled:
		return "Cancelled"
	case model.Skipped:
		return "Skipped"
	}
	return string(s)
}

func modeLabel(m string) string {
	switch m {
	case model.ModeAuto:
		return "Auto"
	case model.ModeNotify:
		return "Notify only"
	}
	return "Ask"
}

// whenText says when an automation runs, in the dashboard language.
func whenText(lang string, t model.AutomationTrigger) string {
	switch t.Kind {
	case model.TriggerSchedule:
		if len(t.Days) == 0 || len(t.Days) == 7 {
			return fmt.Sprintf(T(lang, "Daily at %s"), t.Time)
		}
		names := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
		var ds []string
		for _, d := range t.Days {
			if d >= 0 && d < 7 {
				ds = append(ds, T(lang, names[d]))
			}
		}
		return fmt.Sprintf(T(lang, "%s at %s"), strings.Join(ds, ", "), t.Time)
	case model.TriggerInterval:
		return fmt.Sprintf(T(lang, "Every %d hours"), t.Hours)
	case model.TriggerCommits:
		return T(lang, "On new commits")
	}
	return T(lang, "Manual only")
}
