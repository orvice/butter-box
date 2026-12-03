package admin

import (
	"bytes"
	"embed"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed web/templates/*.html web/assets/*
var webFS embed.FS

// Options configures the admin page.
type Options struct {
	// Password is ADMIN_PASSWORD. Empty disables the page entirely.
	Password string
	// PiWebEnabled controls whether "返回 Pi Web" links to the proxied root.
	PiWebEnabled bool
	// Source produces status snapshots (a *Collector in production).
	Source Source
}

// Mount registers /admin and /admin/ on mux. Both are always registered, even
// when the page is disabled: without a more specific pattern, /admin/ would
// fall through to the Pi Web proxy mounted at "/".
func Mount(mux *http.ServeMux, opts Options) {
	var h http.Handler = http.NotFoundHandler()
	if strings.TrimSpace(opts.Password) != "" && opts.Source != nil {
		h = newHandler(opts)
	}
	mux.Handle("/admin", h)
	mux.Handle("/admin/", h)
}

type handler struct {
	password     string
	piWebEnabled bool
	source       Source

	now      func() time.Time
	sessions *sessions
	limit    *limiter
	tmpl     *template.Template

	mu      sync.Mutex // serializes checks; guards last
	last    *Snapshot
	lastErr bool
}

func newHandler(opts Options) *handler {
	now := time.Now
	return &handler{
		password:     strings.TrimSpace(opts.Password),
		piWebEnabled: opts.PiWebEnabled,
		source:       opts.Source,
		now:          now,
		sessions:     newSessions(now),
		limit:        newLimiter(now),
		tmpl:         template.Must(template.ParseFS(webFS, "web/templates/*.html")),
	}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")

	switch p := r.URL.Path; {
	case p == "/admin":
		target := "/admin/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	case p == "/admin/":
		if !allow(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		h.index(w, r)
	case p == "/admin/login":
		if !allow(w, r, http.MethodPost) {
			return
		}
		h.login(w, r)
	case p == "/admin/logout":
		if !allow(w, r, http.MethodPost) {
			return
		}
		h.logout(w, r)
	case p == "/admin/refresh":
		if !allow(w, r, http.MethodPost) {
			return
		}
		h.refresh(w, r)
	case p == "/admin/api/status":
		if !allow(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		h.apiStatus(w, r)
	case strings.HasPrefix(p, "/admin/assets/"):
		if !allow(w, r, http.MethodGet, http.MethodHead) {
			return
		}
		h.asset(w, r, strings.TrimPrefix(p, "/admin/assets/"))
	default:
		http.NotFound(w, r)
	}
}

func allow(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func (h *handler) authenticated(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && h.sessions.valid(c.Value)
}

// ----- pages -----

type loginView struct {
	Error string
}

type dashView struct {
	S            *Snapshot
	Notice       string
	PiWebEnabled bool
}

func (h *handler) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *handler) index(w http.ResponseWriter, r *http.Request) {
	if !h.authenticated(r) {
		h.render(w, http.StatusOK, "login", loginView{})
		return
	}
	snap, failed := h.check(r)
	h.render(w, http.StatusOK, "dashboard", h.view(snap, failed))
}

func (h *handler) view(snap *Snapshot, failed bool) dashView {
	v := dashView{S: snap, PiWebEnabled: h.piWebEnabled}
	if failed {
		if snap != nil {
			v.Notice = "刷新失败，正在显示上次检查结果"
		} else {
			v.Notice = "刷新失败，暂无可显示的检查结果"
		}
	}
	return v
}

// check runs a fresh check. A concurrent caller that waited for another
// check reuses its result instead of running again. On failure the previous
// snapshot, if any, is returned with failed set.
func (h *handler) check(r *http.Request) (snap *Snapshot, failed bool) {
	started := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last != nil && !h.lastErr && h.last.CheckedAt.After(started) {
		return h.last, false
	}
	next, err := h.source.Collect(r.Context())
	if err != nil || next == nil {
		h.lastErr = true
		return h.last, true
	}
	h.last, h.lastErr = next, false
	return next, false
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	key := clientKey(r)
	if !h.limit.allowed(key) {
		w.Header().Set("Retry-After", "60")
		h.render(w, http.StatusTooManyRequests, "login", loginView{Error: "尝试次数过多，请稍后再试。"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		h.render(w, http.StatusBadRequest, "login", loginView{Error: "请求无效，请重试。"})
		return
	}
	if !passwordMatches(h.password, r.PostForm.Get("password")) {
		h.limit.failure(key)
		h.render(w, http.StatusUnauthorized, "login", loginView{Error: "密码不正确，请重试。"})
		return
	}
	h.limit.success(key)
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    h.sessions.create(),
		Path:     "/admin",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   isSecure(r),
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(cookieName); err == nil {
		h.sessions.revoke(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Path: "/admin", MaxAge: -1,
		HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

// refresh returns the dashboard body as an HTML fragment for the in-page
// refresh button. A failed check answers 503 and the page keeps what it has.
func (h *handler) refresh(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !h.authenticated(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	snap, failed := h.check(r)
	if failed {
		http.Error(w, "refresh failed", http.StatusServiceUnavailable)
		return
	}
	h.render(w, http.StatusOK, "content", h.view(snap, false))
}

// apiStatus is the JSON status endpoint. It needs the admin session like the
// page does; it returns the last check, running one if none exists yet.
func (h *handler) apiStatus(w http.ResponseWriter, r *http.Request) {
	if !h.authenticated(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	h.mu.Lock()
	snap := h.last
	h.mu.Unlock()
	if snap == nil {
		var failed bool
		if snap, failed = h.check(r); failed || snap == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"refresh_failed"}`))
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snap)
}

func (h *handler) asset(w http.ResponseWriter, r *http.Request, name string) {
	var ctype string
	switch name {
	case "admin.css":
		ctype = "text/css; charset=utf-8"
	case "admin.js":
		ctype = "text/javascript; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := webFS.ReadFile("web/assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(data)
}
