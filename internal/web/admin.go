package web

import (
	"encoding/json"
	"errors"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/unity"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/notify"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
)

// ---- credentials ----

type credRow struct {
	secrets.Meta
	UsedBy []string
}

func (s *Server) credentialsPage(w http.ResponseWriter, r *http.Request) {
	list, err := s.Vault.List()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	used := map[string][]string{}
	projects, _ := s.Store.ListProjects()
	for _, p := range projects {
		for _, n := range pipeline.CredentialsUsedBy(p.Config) {
			used[n] = append(used[n], p.Name)
		}
	}
	discord := s.Store.Setting("discord.credential", "DISCORD_WEBHOOK")
	used[discord] = append(used[discord], "Discord notifications")
	type group struct {
		Kind secrets.Kind
		Rows []credRow
	}
	var groups []group
	have := map[string]bool{}
	for _, g := range secrets.Grouped(list, "") {
		gr := group{Kind: g.Kind}
		for _, m := range g.Items {
			gr.Rows = append(gr.Rows, credRow{Meta: m, UsedBy: used[m.Name]})
			have[m.Name] = true
		}
		groups = append(groups, gr)
	}
	suggest := map[string]string{}
	for _, k := range secrets.Kinds {
		suggest[k.ID] = secrets.SuggestName(list, k.ID)
	}
	suggestJSON, _ := json.Marshal(suggest)
	prefillKind := r.URL.Query().Get("kind")
	if prefillKind == "" {
		prefillKind = secrets.KindItchButler
	}
	var missing []string
	for name, users := range used {
		if !have[name] && !(name == discord && len(users) == 1) {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	prefill := r.URL.Query().Get("name")
	if prefill == "" {
		prefill = suggest[prefillKind]
	}
	s.render(w, r, "credentials", "Credentials", "credentials", map[string]any{
		"Groups": groups, "Count": len(list), "Missing": missing, "Prefill": prefill, "PrefillKind": prefillKind,
		"Suggest": template.JS(suggestJSON),
	})
}

func (s *Server) credentialSave(w http.ResponseWriter, r *http.Request) {
	name := strings.ToUpper(strings.TrimSpace(r.FormValue("name")))
	value := r.FormValue("value")
	kind := r.FormValue("kind")
	desc := strings.TrimSpace(r.FormValue("description"))
	existed := s.Vault.Has(name)
	if kind == secrets.KindWebhook && value != "" {
		value = strings.TrimSpace(value)
		if err := notify.CheckURL(value); err != nil { // updates only go to Discord; say so now, not after a build
			redirectErr(w, r, "/credentials?kind=webhook&name="+url.QueryEscape(name)+"#add", err)
			return
		}
	}
	if err := s.Vault.Set(name, kind, desc, value); err != nil {
		redirectErr(w, r, "/credentials", err)
		return
	}
	what := "add credential"
	if existed {
		what = "update credential"
	}
	s.Store.Audit(actor(r), what, 0, name) // never the value
	redirect(w, r, "/credentials", "Saved: "+name)
}

// credentialTest posts a test message to a webhook credential, so you know it works before a build needs it.
func (s *Server) credentialTest(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.Vault.Has(name) {
		http.NotFound(w, r)
		return
	}
	d := &notify.Discord{Webhook: func() string { v, _ := s.Vault.Value(name); return v }}
	err := d.Send(r.Context(), "👋 Test message from BlondieBuilder: build updates will appear here.")
	s.Store.Audit(actor(r), "test webhook", 0, name)
	if err != nil {
		redirectErr(w, r, "/credentials", errors.New(name+": "+err.Error()))
		return
	}
	redirect(w, r, "/credentials", "Test message sent: "+name)
}

func (s *Server) credentialDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.Vault.Has(name) {
		http.NotFound(w, r)
		return
	}
	if err := s.Vault.Delete(name); err != nil {
		redirectErr(w, r, "/credentials", err)
		return
	}
	s.Store.Audit(actor(r), "delete credential", 0, name)
	redirect(w, r, "/credentials", "Deleted: "+name)
}

func credList(s *Server) []secrets.Meta {
	list, _ := s.Vault.List()
	return list
}

// ---- settings ----

var settingKeys = []string{"unity.editorRoots", "entro.repo", "entro.dotnet", "blondie.repo", "butler.path", "discord.credential", "dashboard.url", "listen.extra",
	pipeline.SettingPostPasses, queue.SettingEngineSlots, queue.SettingMinFreeGB}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	vals := map[string]string{}
	for _, k := range settingKeys {
		vals[k] = s.Store.Setting(k, "")
	}
	vals["discord.credential"] = s.Store.Setting("discord.credential", "DISCORD_WEBHOOK")
	vals[pipeline.SettingPostPasses] = s.Store.Setting(pipeline.SettingPostPasses, "on")
	vals[queue.SettingEngineSlots] = strconv.Itoa(s.Queue.EngineSlots())
	vals[queue.SettingMinFreeGB] = s.Store.Setting(queue.SettingMinFreeGB, strconv.Itoa(queue.DefaultMinFreeGB))
	s.render(w, r, "settings", "Settings", "settings", map[string]any{
		"V":             vals,
		"HasPassword":   s.Store.Setting("auth.passwordHash", "") != "",
		"UnityVersions": unity.InstalledVersions(vals["unity.editorRoots"]),
		"UnityRoots":    unity.EditorRoots(vals["unity.editorRoots"]),
		"Paths":         s.Exec.Paths,
		"Credentials":   credList(s),
		"DataDir":       s.DataDir,
	})
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		http.Error(w, "settings can only be changed on the PC running BlondieBuilder", 403)
		return
	}
	r.ParseForm()
	for _, k := range settingKeys {
		// Only fields the request sends are changed, so a post of one setting (an agent, a script) can't blank
		// the rest. An unticked checkbox sends nothing, so the dashboard's own form says it sent every field.
		if _, sent := r.PostForm[k]; sent || r.PostForm.Get("form") == "settings" {
			s.Store.SetSetting(k, strings.TrimSpace(r.PostForm.Get(k)))
		}
	}
	if pw := r.FormValue("password"); pw != "" {
		if len(pw) < 10 {
			redirectErr(w, r, "/settings", errors.New("use a dashboard password of at least 10 characters"))
			return
		}
		hash, err := HashPassword(pw)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		s.Store.SetSetting("auth.passwordHash", hash)
		s.sessions.Range(func(k, _ any) bool { s.sessions.Delete(k); return true }) // sign every device out
	}
	if r.FormValue("clearPassword") == "on" {
		s.Store.SetSetting("auth.passwordHash", "")
		s.sessions.Range(func(k, _ any) bool { s.sessions.Delete(k); return true })
	}
	s.Store.Audit(actor(r), "change settings", 0, "")
	redirect(w, r, "/settings", "Saved. Listening changes apply after a restart")
}

func (s *Server) activityPage(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListAudit(500)
	who := r.URL.Query().Get("who")
	var shown []model.AuditEntry
	for _, e := range list {
		isAgent := strings.HasPrefix(e.Actor, "agent:")
		if (who == "agents" && !isAgent) || (who == "people" && isAgent) {
			continue
		}
		if len(shown) < 200 {
			shown = append(shown, e)
		}
	}
	s.render(w, r, "activity", "Activity", "activity", map[string]any{"Entries": shown, "Names": s.projectNames(), "Who": who})
}

// ---- queue ----

func (s *Server) queuePause(w http.ResponseWriter, r *http.Request) {
	s.Queue.SetPaused(true)
	s.Store.Audit(actor(r), "pause queue", 0, "")
	back(w, r)
}

func (s *Server) queueResume(w http.ResponseWriter, r *http.Request) {
	s.Queue.SetPaused(false)
	s.Store.Audit(actor(r), "resume queue", 0, "")
	back(w, r)
}

func (s *Server) sidebarPartial(w http.ResponseWriter, r *http.Request) {
	s.partial(w, r, "home", "sidebar", View{Side: s.sidebar(), Lang: s.lang(r)})
}

// back returns to the page the request came from, on this site only.
func back(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, localReferer(r, "/"), http.StatusSeeOther)
}

func localReferer(r *http.Request, def string) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Path == "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return def
	}
	return u.RequestURI()
}
