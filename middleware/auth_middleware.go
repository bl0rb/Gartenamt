package middleware

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

// ContextKey für Session-Daten
type ContextKey string

const (
	SessionContextKey ContextKey = "session"
	UserContextKey    ContextKey = "user"
)

// ErrorRenderer wird beim Start von handlers.init() gesetzt (siehe
// handlers.RenderErrorPage) und rendert Fehlerseiten im Layout statt
// Plaintext. Die Verdrahtung läuft über diese Variable statt über einen
// direkten Import, weil handlers bereits middleware importiert - ein
// Rückimport middleware -> handlers wäre ein Zyklus.
var ErrorRenderer func(w http.ResponseWriter, r *http.Request, status int, title, message, backURL string)

// renderError liefert eine Fehlerseite im Layout, sofern ErrorRenderer
// registriert ist, und fällt andernfalls (z.B. in Tests ohne handlers-Import)
// auf http.Error zurück.
func renderError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	if ErrorRenderer != nil {
		ErrorRenderer(w, r, status, title, message, "/")
		return
	}
	http.Error(w, message, status)
}

// RequireAuth Middleware für geschützte Routen
func RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Session-Cookie lesen
		cookie, err := r.Cookie("session_id")
		if err != nil {
			// Kein Cookie = redirect zu Login
			redirectToLogin(w, r)
			return
		}

		// Session validieren
		session, err := services.GlobalAuth.ValidateSession(cookie.Value)
		if errors.Is(err, services.ErrSessionUnverified) {
			// Datenbankfehler: kein Zugriff, aber auch keine Abmeldung
			log.Printf("ERROR: %q: %v", r.URL.Path, err)
			sessionUnverified(w, r)
			return
		}
		if err != nil {
			// Ungültige Session = Cookie löschen und redirect
			ClearSessionCookie(w)
			redirectToLogin(w, r)
			return
		}

		// Das Cookie läuft mit der Sitzung mit, sonst verfiele es trotz
		// Aktivität 24 Stunden nach der Anmeldung.
		SetSessionCookie(w, session)

		// Erzwungene Passwortänderung: bis zur Änderung des Initialpassworts
		// sind nur Profil (mit Passwortformular) und Passwortänderung erreichbar
		if session.MustChangePassword && r.URL.Path != "/profile" && r.URL.Path != "/change-password" {
			http.Redirect(w, r, "/profile", http.StatusSeeOther)
			return
		}

		// Session in Context einbetten
		ctx := context.WithValue(r.Context(), SessionContextKey, session)

		// Request mit Context weiterleiten
		next.ServeHTTP(w, r.WithContext(ctx))
	}
}

// RequireAdmin Middleware für Admin-Routen
func RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		session := GetSessionFromContext(r.Context())
		if session == nil || session.Role != "admin" {
			renderError(w, r, http.StatusForbidden, "Zugriff verweigert", "Für diese Aktion sind Administrator-Rechte erforderlich.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireBackoffice erlaubt Zugriff für Rollen mit Verwaltungszugriff.
func RequireBackoffice(next http.HandlerFunc) http.HandlerFunc {
	return RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		session := GetSessionFromContext(r.Context())
		if session == nil || !models.IsBackofficeRole(session.Role) {
			renderError(w, r, http.StatusForbidden, "Zugriff verweigert", "Für diese Aktion sind Verwaltungsrechte erforderlich.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequirePermission erlaubt Zugriff nur bei expliziter Berechtigung.
func RequirePermission(permission string, next http.HandlerFunc) http.HandlerFunc {
	return RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		session := GetSessionFromContext(r.Context())
		if session == nil || !models.RoleHasPermission(session.Role, permission) {
			renderError(w, r, http.StatusForbidden, "Zugriff verweigert", "Ihnen fehlt die erforderliche Berechtigung für diese Aktion.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// CSRFProtect weist state-ändernde Requests ab, deren Origin/Referer nicht zum
// eigenen Host passt. Fehlen beide Header, entscheidet das Session-Cookie:
// ohne Cookie ist kein CSRF möglich, mit Cookie wird abgewiesen.
func CSRFProtect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !sameOriginRequest(r) {
				// Häufigste Ursache neben echten Angriffen: ein Reverse-Proxy,
				// der den ursprünglichen Host nicht weiterreicht.
				log.Printf("Anfrage auf %.200q blockiert (Cross-Origin): Origin %.200q, Referer %.200q, Host %.200q",
					r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Referer"), r.Host)
				renderError(w, r, http.StatusForbidden, "Zugriff verweigert",
					"Die Anfrage wurde aus Sicherheitsgründen blockiert (Cross-Origin). Steht ein Reverse-Proxy vor der Anwendung, muss er den ursprünglichen Host weiterreichen.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func sameOriginRequest(r *http.Request) bool {
	check := func(raw string) bool {
		parsed, err := url.Parse(raw)
		if err != nil {
			return false
		}
		return strings.EqualFold(parsed.Host, r.Host)
	}

	if origin := r.Header.Get("Origin"); origin != "" {
		// "Origin: null" (z.B. sandboxed iframe) ist nie same-origin
		if origin == "null" {
			return false
		}
		return check(origin)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return check(referer)
	}

	// Weder Origin noch Referer vorhanden: Browser senden bei Cross-Origin-
	// POSTs immer einen Origin-Header, und dank "Referrer-Policy: same-origin"
	// bleibt bei eigenen Formularen der Referer erhalten. Traegt die Anfrage
	// trotzdem ein Session-Cookie, stammt sie nicht aus der Anwendung - dann
	// wird abgewiesen statt durchgelassen. Anfragen ohne Session-Cookie
	// koennen kein CSRF sein und bleiben erlaubt.
	if _, err := r.Cookie("session_id"); err == nil {
		return false
	}

	return true
}

// OptionalAuth Middleware für Routen die sowohl authenticated als auch anonymous funktionieren
func OptionalAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Session-Cookie lesen (ohne Fehler bei fehlendem Cookie)
		cookie, err := r.Cookie("session_id")
		if err == nil {
			// Session validieren
			session, err := services.GlobalAuth.ValidateSession(cookie.Value)
			if err == nil {
				// Gültige Session in Context einbetten
				ctx := context.WithValue(r.Context(), SessionContextKey, session)
				r = r.WithContext(ctx)
			} else if errors.Is(err, services.ErrSessionUnverified) {
				log.Printf("ERROR: %q: %v", r.URL.Path, err)
			} else {
				// Ungültige Session = Cookie löschen
				ClearSessionCookie(w)
			}
		}

		next.ServeHTTP(w, r)
	}
}

// CheckLoginStatus prüft ob der Benutzer eingeloggt ist (für Templates)
func CheckLoginStatus(next http.HandlerFunc) http.HandlerFunc {
	return OptionalAuth(next)
}

// Hilfsfunktionen

// GetSessionFromContext extrahiert die Session aus dem Context
func GetSessionFromContext(ctx context.Context) *services.Session {
	if session, ok := ctx.Value(SessionContextKey).(*services.Session); ok {
		return session
	}
	return nil
}

// IsAuthenticated prüft ob eine Anfrage authentifiziert ist
func IsAuthenticated(r *http.Request) bool {
	return GetSessionFromContext(r.Context()) != nil
}

// IsAdmin prüft ob der aktuelle Benutzer Administrator ist
func IsAdmin(r *http.Request) bool {
	session := GetSessionFromContext(r.Context())
	return session != nil && session.Role == "admin"
}

// HasPermission prüft eine konkrete Berechtigung der aktuellen Session.
// Handler nutzen sie, um dieselbe Bedingung zu prüfen wie ihre Route - so
// bleibt der Schutz bestehen, falls eine Route einmal ohne
// RequirePermission registriert wird.
func HasPermission(r *http.Request, permission string) bool {
	session := GetSessionFromContext(r.Context())
	return session != nil && models.RoleHasPermission(session.Role, permission)
}

// IsBackoffice prüft ob die aktuelle Rolle Verwaltungszugriff hat.
func IsBackoffice(r *http.Request) bool {
	session := GetSessionFromContext(r.Context())
	return session != nil && models.IsBackofficeRole(session.Role)
}

// GetCurrentUser gibt den aktuellen Benutzer zurück
func GetCurrentUser(r *http.Request) *services.Session {
	return GetSessionFromContext(r.Context())
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	// AJAX-Requests erhalten JSON-Response
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error": "Authentication required", "redirect": "/login"}`))
		return
	}

	// Nach der Anmeldung geht es per GET weiter. Das Ziel eines abgelaufenen
	// Formulars nimmt oft nur POST an, dann bleibt es bei der Startseite.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	// Normale Requests werden zu Login weitergeleitet
	http.Redirect(w, r, "/login?redirect="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
}

// sessionUnverified beantwortet Anfragen, deren Sitzung sich wegen eines
// Datenbankfehlers nicht prüfen lässt.
func sessionUnverified(w http.ResponseWriter, r *http.Request) {
	unavailable(w, r, "Ihre Anmeldung kann gerade nicht geprüft werden. Bitte versuchen Sie es gleich noch einmal.")
}

// unavailable antwortet mit 503, je nach Anfrage als JSON oder als Seite.
func unavailable(w http.ResponseWriter, r *http.Request, message string) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error": "` + message + `"}`))
		return
	}
	renderError(w, r, http.StatusServiceUnavailable, "Vorübergehend nicht verfügbar", message)
}

// secureCookies steuert das Secure-Attribut der Session-Cookies: aktiv im
// HTTPS-Server-Modus, deaktiviert im HTTP-Desktop-Modus (nur localhost).
var secureCookies = true

// SetSecureCookies konfiguriert das Secure-Attribut der Session-Cookies
// (einmalig beim Start, vor dem ersten Request).
func SetSecureCookies(secure bool) {
	secureCookies = secure
}

// ClearSessionCookie löscht das Session-Cookie.
func ClearSessionCookie(w http.ResponseWriter) {
	cookie := &http.Cookie{
		Name:     "session_id",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secureCookies,
		SameSite: http.SameSiteStrictMode,
	}
	replaceCookie(w, cookie)
}

// SetSessionCookie setzt das Session-Cookie mit der Restlaufzeit der Sitzung
func SetSessionCookie(w http.ResponseWriter, session *services.Session) {
	cookie := &http.Cookie{
		Name:     "session_id",
		Value:    session.ID,
		Path:     "/",
		MaxAge:   max(1, int(time.Until(session.ExpiresAt()).Seconds())),
		HttpOnly: true,
		Secure:   secureCookies,
		SameSite: http.SameSiteStrictMode,
	}
	replaceCookie(w, cookie)
}

// replaceCookie ersetzt ein in derselben Antwort bereits gesetztes Cookie: beim
// Abmelden nach einem Restore hat RequireAuth es schon verlängert. Die Anwendung
// verwendet nur das Session-Cookie.
func replaceCookie(w http.ResponseWriter, cookie *http.Cookie) {
	w.Header().Set("Set-Cookie", cookie.String())
}
