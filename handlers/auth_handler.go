package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
)

// LoginHandler zeigt Login-Formular oder verarbeitet Login
func LoginHandler(w http.ResponseWriter, r *http.Request) {
	// Bereits eingeloggte Benutzer zur Hauptseite weiterleiten
	if middleware.IsAuthenticated(r) {
		session := middleware.GetSessionFromContext(r.Context())
		if session != nil && models.IsBackofficeRole(session.Role) {
			http.Redirect(w, r, "/admin", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/profile", http.StatusSeeOther)
		return
	}

	if r.Method == "POST" {
		username := strings.TrimSpace(r.FormValue("username"))
		password := r.FormValue("password")
		redirectURL := safeRedirectPath(r.FormValue("redirect"))

		// Validierung
		if username == "" || password == "" {
			showLoginWithError(w, r, "Benutzername und Passwort sind erforderlich", redirectURL)
			return
		}

		// IP und User-Agent für Session-Logging
		ipAddress := getClientIP(r)
		userAgent := r.Header.Get("User-Agent")

		// Login-Versuch
		session, err := services.GlobalAuth.Login(username, password, ipAddress, userAgent)
		if errors.Is(err, models.ErrInvalidUsername) {
			showLoginWithError(w, r, err.Error(), redirectURL)
			return
		}
		if err != nil {
			log.Printf("Login-Fehler für Benutzer %q von IP %s: %v", username, ipAddress, err)
			// Ins Audit-Log gehört nur der Versuch, der eine Sperre auslöst -
			// sonst ließe es sich ohne Anmeldung fluten.
			switch {
			case errors.Is(err, services.ErrAccountLocked):
				writeAuditAs(r, nil, "", "ANMELDUNG_GESPERRT", fmt.Sprintf("Anmeldung für %q nach zu vielen Fehlversuchen gesperrt", username), nil, nil)
			case errors.Is(err, services.ErrIPLocked):
				writeAuditAs(r, nil, "", "ANMELDUNG_GESPERRT", fmt.Sprintf("Anmeldungen von IP %s nach zu vielen Fehlversuchen gesperrt, zuletzt für %q", ipAddress, username), nil, nil)
			}

			switch {
			case errors.Is(err, services.ErrLoginThrottled):
				showLoginWithError(w, r, "Zu viele fehlgeschlagene Anmeldeversuche. Bitte versuchen Sie es in 15 Minuten erneut.", redirectURL)
			case errors.Is(err, services.ErrLoginBusy):
				showLoginWithError(w, r, "Gerade laufen zu viele Anmeldungen gleichzeitig. Bitte versuchen Sie es gleich noch einmal.", redirectURL)
			default:
				showLoginWithError(w, r, "Ungültige Anmeldedaten", redirectURL)
			}
			return
		}

		// Session-Cookie setzen
		middleware.SetSessionCookie(w, session)

		// Erfolgreiche Anmeldung
		writeAuditAs(r, &session.UserID, session.Username, "ANMELDUNG", fmt.Sprintf("Benutzer %s angemeldet", session.Username), nil, nil)
		log.Printf("Erfolgreiche Anmeldung: %q (Role: %s, IP: %s)", session.Username, session.Role, ipAddress)

		// Weiterleitung (nur anwendungsinterne Ziele, siehe safeRedirectPath)
		if redirectURL != "" {
			http.Redirect(w, r, redirectURL, http.StatusSeeOther)
		} else {
			if models.IsBackofficeRole(session.Role) {
				http.Redirect(w, r, "/admin", http.StatusSeeOther)
			} else {
				http.Redirect(w, r, "/profile", http.StatusSeeOther)
			}
		}
		return
	}

	// GET Request - Login-Formular anzeigen
	redirectURL := safeRedirectPath(r.URL.Query().Get("redirect"))

	data := map[string]interface{}{
		"Title":       "Anmeldung",
		"RedirectURL": redirectURL,
	}
	if message := r.URL.Query().Get("message"); message == "logout" || message == "restore" {
		data["message"] = message
	}
	addInitialCredentials(data)

	tmpl := template.Must(LoadTemplate("templates/login.html"))
	renderTemplate(w, r, tmpl, data)
}

// safeRedirectPath laesst als Weiterleitungsziel nur anwendungsinterne Pfade
// zu. Ohne diese Pruefung schickt ein Link der Form
// /login?redirect=https://fremde.tld den Benutzer nach erfolgreicher Anmeldung
// auf eine fremde Seite - ein bequemer Phishing-Baustein, weil der Link auf die
// echte Adresse der Anwendung zeigt und die Anmeldung normal funktioniert.
func safeRedirectPath(raw string) string {
	if raw == "" {
		return ""
	}

	// Kein absoluter oder protokollrelativer Verweis ("//host"). Browser lesen
	// "\" wie "/", ein eigenes Ziel enthält nie einen.
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return ""
	}

	// Steuerzeichen wuerden den Location-Header zerlegen.
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}

	if parsed, err := url.Parse(raw); err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return ""
	}

	// http.Redirect bereinigt den Pfad vor dem Senden ("/./x" wird zu "/x").
	// Dieselbe Bereinigung hier, damit die übrigen Prüfungen das Ziel sehen, das
	// der Browser bekommt.
	target, query, hasQuery := strings.Cut(raw, "?")
	cleaned := path.Clean(target)
	if strings.HasSuffix(target, "/") && cleaned != "/" {
		cleaned += "/"
	}

	// Auch in prozentkodierter Form kein protokollrelativer Verweis: manche
	// Proxys und Browser normalisieren %2f, bevor sie das Ziel auswerten.
	decoded, err := url.PathUnescape(cleaned)
	if err != nil || strings.HasPrefix(decoded, "//") || strings.HasPrefix(decoded, "/\\") {
		return ""
	}

	// Zurueck auf die Login-Seite waere eine Schleife.
	if strings.TrimSuffix(decoded, "/") == "/login" {
		return ""
	}

	if hasQuery {
		cleaned += "?" + query
	}
	return cleaned
}

// addInitialCredentials ergänzt die Initial-Zugangsdaten des Standard-Admins,
// solange dessen Initialpasswort noch nicht geändert wurde.
func addInitialCredentials(data map[string]interface{}) {
	if username, password, ok := services.InitialAdminCredentials(); ok {
		data["InitialUsername"] = username
		data["InitialPassword"] = password
	}
}

// LogoutHandler meldet Benutzer ab
func LogoutHandler(w http.ResponseWriter, r *http.Request) {
	// Session-Cookie lesen
	cookie, err := r.Cookie("session_id")
	if err == nil {
		// Session invalidieren
		session := services.GlobalAuth.GetSessionInfo(cookie.Value)
		services.GlobalAuth.Logout(cookie.Value)
		if session != nil {
			writeAuditAs(r, &session.UserID, session.Username, "ABMELDUNG", fmt.Sprintf("Benutzer %s abgemeldet", session.Username), nil, nil)
		}
	}

	// Session-Cookie löschen
	middleware.ClearSessionCookie(w)

	// Zur Login-Seite weiterleiten
	http.Redirect(w, r, "/login?message=logout", http.StatusSeeOther)
}

// ProfileHandler zeigt Benutzerprofil
func ProfileHandler(w http.ResponseWriter, r *http.Request) {
	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		http.Error(w, "Nicht authentifiziert", http.StatusUnauthorized)
		return
	}

	// Success message handling
	successMsg := ""
	if r.URL.Query().Get("success") == "password_changed" {
		successMsg = "password_changed"
	}

	user, err := models.GetUserByID(session.UserID)
	if err != nil {
		http.Error(w, "Benutzer nicht gefunden", http.StatusNotFound)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/profile.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":   "Profil",
		"User":    user,
		"Success": successMsg,
	}))
}

// ChangePasswordHandler handles password changes for current user
func ChangePasswordHandler(w http.ResponseWriter, r *http.Request) {
	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		http.Error(w, "Nicht authentifiziert", http.StatusUnauthorized)
		return
	}

	if r.Method == "POST" {
		currentPassword := r.FormValue("current_password")
		newPassword := r.FormValue("new_password")
		confirmPassword := r.FormValue("confirm_password")

		// Validate input
		if currentPassword == "" || newPassword == "" || confirmPassword == "" {
			showProfileWithError(w, r, "Alle Felder sind erforderlich", session)
			return
		}

		if newPassword != confirmPassword {
			showProfileWithError(w, r, "Neue Passwörter stimmen nicht überein", session)
			return
		}

		if err := models.ValidatePasswordForUser(newPassword, session.Username); err != nil {
			showProfileWithError(w, r, err.Error(), session)
			return
		}

		// Load current user
		user, err := models.GetUserByID(session.UserID)
		if err != nil {
			http.Error(w, "Benutzer nicht gefunden", http.StatusNotFound)
			return
		}

		// Verify current password
		if !user.ValidatePassword(currentPassword) {
			showProfileWithError(w, r, "Aktuelles Passwort ist falsch", session)
			return
		}

		// Sonst bliebe ein Initialpasswort gültig, das andere kennen.
		if newPassword == currentPassword {
			showProfileWithError(w, r, "Das neue Passwort muss sich vom aktuellen unterscheiden", session)
			return
		}

		wasInitialPassword := user.MustChangePassword

		// Change password
		if err := user.ChangePassword(newPassword); err != nil {
			showProfileWithError(w, r, "Fehler beim Ändern des Passworts", session)
			return
		}

		// Initial-Zugangsdaten nicht länger auf der Login-Seite anzeigen
		if wasInitialPassword {
			services.ClearInitialAdminCredentials()
		}

		// Invalidate all other sessions for this user
		services.GlobalAuth.InvalidateOtherUserSessions(user.ID, session.ID)

		writeAudit(r, "PASSWORT_GEAENDERT", fmt.Sprintf("Benutzer %s hat das eigene Passwort geändert", user.Username), nil, nil)
		log.Printf("Passwort geändert für Benutzer: %q", user.Username)

		// Redirect with success message
		http.Redirect(w, r, "/profile?success=password_changed", http.StatusSeeOther)
		return
	}

	// Should not reach here as profile page handles GET
	http.Redirect(w, r, "/profile", http.StatusSeeOther)
}

// AdminUserEditHandler handles user editing (admin only)
func AdminUserEditHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userID, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige Benutzer-ID", http.StatusBadRequest)
		return
	}

	user, err := models.GetUserByID(userID)
	if err != nil {
		http.Error(w, "Benutzer nicht gefunden", http.StatusNotFound)
		return
	}

	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		http.Error(w, "Nicht authentifiziert", http.StatusUnauthorized)
		return
	}

	// Konten mit hoeherem Rang als dem eigenen bleiben unantastbar - sonst
	// genuegt ein Passwort-Reset auf dem Admin-Konto zur Uebernahme.
	if !models.CanManageRole(session.Role, user.Role) {
		http.Error(w, "Zugriff verweigert - dieses Konto liegt über Ihrer Berechtigung", http.StatusForbidden)
		return
	}

	if r.Method == "POST" {
		action := r.FormValue("action")

		switch action {
		case "update":
			username := strings.TrimSpace(r.FormValue("username"))
			email := strings.TrimSpace(r.FormValue("email"))
			role := models.NormalizeRole(r.FormValue("role"))
			active := r.FormValue("active") == "1"

			if username == "" || email == "" {
				showUserEditWithError(w, r, user, "Benutzername und E-Mail sind erforderlich")
				return
			}

			if err := models.ValidateUsername(username); err != nil {
				showUserEditWithError(w, r, user, err.Error())
				return
			}

			// Check if username is taken by another user
			if username != user.Username && models.UserExists(username) {
				showUserEditWithError(w, r, user, "Benutzername bereits vergeben")
				return
			}

			if role != user.Role {
				// Die eigene Rolle zu aendern waere der direkte Weg zur
				// Selbstbefoerderung.
				if user.ID == session.UserID {
					showUserEditWithError(w, r, user, "Die eigene Rolle kann nicht geändert werden")
					return
				}
				if !models.CanManageRole(session.Role, role) {
					showUserEditWithError(w, r, user, "Diese Rolle dürfen Sie nicht vergeben")
					return
				}
			}

			if !active && user.ID == session.UserID {
				showUserEditWithError(w, r, user, "Das eigene Konto kann nicht deaktiviert werden")
				return
			}

			if err := models.UpdateUser(userID, username, email, role, active); err != nil {
				showUserEditWithError(w, r, user, userChangeError(err, "Fehler beim Aktualisieren des Benutzers"))
				return
			}

			if role != user.Role || !active || username != user.Username {
				// Neu anmelden mit neuem Namen oder neuen Rechten. Maßgeblich ist
				// die Datenbank, jede Anfrage gleicht sie ab (ValidateSession).
				services.GlobalAuth.InvalidateUserSessions(userID)
			}

			writeAudit(r, "BENUTZER_AKTUALISIERT",
				fmt.Sprintf("Benutzer %s aktualisiert", username),
				map[string]interface{}{"username": user.Username, "email": user.Email, "rolle": user.Role, "aktiv": user.Active},
				map[string]interface{}{"username": username, "email": email, "rolle": role, "aktiv": active})

			log.Printf("Benutzer aktualisiert: %q (Role: %s, Active: %v)", username, role, active)
			http.Redirect(w, r, "/admin/users?success=user_updated", http.StatusSeeOther)
			return

		case "reset_password":
			newPassword := r.FormValue("new_password")
			confirmPassword := r.FormValue("confirm_password")

			if newPassword == "" || confirmPassword == "" {
				showUserEditWithError(w, r, user, "Neue Passwörter sind erforderlich")
				return
			}

			if newPassword != confirmPassword {
				showUserEditWithError(w, r, user, "Passwörter stimmen nicht überein")
				return
			}

			if err := models.ValidatePasswordForUser(newPassword, user.Username); err != nil {
				showUserEditWithError(w, r, user, err.Error())
				return
			}

			// Vom Admin vergebenes Passwort ist nur temporär: der Benutzer muss
			// beim nächsten Login ein eigenes Passwort setzen
			if err := models.SetInitialPassword(user.ID, newPassword); err != nil {
				showUserEditWithError(w, r, user, "Fehler beim Ändern des Passworts")
				return
			}

			// Invalidate all sessions for this user
			services.GlobalAuth.InvalidateUserSessions(userID)

			writeAudit(r, "PASSWORT_ZURUECKGESETZT",
				fmt.Sprintf("Passwort für Benutzer %s zurückgesetzt (Änderung beim nächsten Login erzwungen)", user.Username),
				nil, map[string]interface{}{"benutzer": user.Username, "benutzer_id": user.ID})

			log.Printf("Passwort zurückgesetzt für Benutzer: %q", user.Username)
			http.Redirect(w, r, "/admin/users?success=password_reset", http.StatusSeeOther)
			return

		case "deactivate":
			if user.ID == session.UserID {
				showUserEditWithError(w, r, user, "Das eigene Konto kann nicht deaktiviert werden")
				return
			}

			if err := models.DeactivateUser(userID); err != nil {
				showUserEditWithError(w, r, user, userChangeError(err, "Fehler beim Deaktivieren des Benutzers"))
				return
			}

			// Invalidate all sessions for this user
			services.GlobalAuth.InvalidateUserSessions(userID)

			writeAudit(r, "BENUTZER_DEAKTIVIERT",
				fmt.Sprintf("Benutzer %s deaktiviert", user.Username),
				map[string]interface{}{"aktiv": true}, map[string]interface{}{"aktiv": false, "benutzer": user.Username})

			log.Printf("Benutzer deaktiviert: %q", user.Username)
			http.Redirect(w, r, "/admin/users?success=user_deactivated", http.StatusSeeOther)
			return

		case "reactivate":
			if err := models.ReactivateUser(userID); err != nil {
				showUserEditWithError(w, r, user, "Fehler beim Reaktivieren des Benutzers")
				return
			}

			writeAudit(r, "BENUTZER_REAKTIVIERT",
				fmt.Sprintf("Benutzer %s reaktiviert", user.Username),
				map[string]interface{}{"aktiv": false}, map[string]interface{}{"aktiv": true, "benutzer": user.Username})

			log.Printf("Benutzer reaktiviert: %q", user.Username)
			http.Redirect(w, r, "/admin/users?success=user_reactivated", http.StatusSeeOther)
			return
		}
	}

	// GET request - show edit form
	tmpl := template.Must(LoadTemplateWithFuncs(adminUsersTemplateFuncMap(), "templates/layout.html", "templates/admin_user_edit.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Benutzer bearbeiten",
		"User":              user,
		"RoleOptions":       models.GetAllRoles(),
		"PermissionCatalog": models.PermissionCatalog(),
	}))
}

// AdminUsersHandlerEnhanced shows enhanced user management
func AdminUsersHandlerEnhanced(w http.ResponseWriter, r *http.Request) {
	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		http.Error(w, "Nicht authentifiziert", http.StatusUnauthorized)
		return
	}

	if r.Method == "POST" {
		username := strings.TrimSpace(r.FormValue("username"))
		email := strings.TrimSpace(r.FormValue("email"))
		password := r.FormValue("password")
		role := models.NormalizeRole(r.FormValue("role"))

		if username == "" || password == "" || email == "" {
			showUsersListWithError(w, r, "Alle Felder sind erforderlich")
			return
		}

		if err := models.ValidateUsername(username); err != nil {
			showUsersListWithError(w, r, err.Error())
			return
		}

		if models.UserExists(username) {
			showUsersListWithError(w, r, "Benutzername bereits vergeben")
			return
		}

		// Ohne diese Pruefung legt jedes Konto mit users.manage einfach einen
		// neuen Admin an und meldet sich damit an.
		if !models.CanManageRole(session.Role, role) {
			showUsersListWithError(w, r, "Diese Rolle dürfen Sie nicht vergeben")
			return
		}

		if err := models.ValidatePasswordForUser(password, username); err != nil {
			showUsersListWithError(w, r, err.Error())
			return
		}

		userRole := models.UserRole(role)

		created, err := models.CreateUser(username, email, password, userRole)
		if err != nil {
			showUsersListWithError(w, r, "Fehler beim Erstellen des Benutzers: "+err.Error())
			return
		}

		writeAudit(r, "BENUTZER_ERSTELLT",
			fmt.Sprintf("Benutzer %s mit Rolle %s angelegt", username, userRole),
			nil, map[string]interface{}{"benutzer": username, "benutzer_id": created.ID, "email": email, "rolle": string(userRole)})

		log.Printf("Neuer Benutzer erstellt: %q (Role: %s)", username, userRole)
		http.Redirect(w, r, "/admin/users?success=user_created", http.StatusSeeOther)
		return
	}

	// GET Request - User-Liste anzeigen
	users, err := models.GetAllUsers()
	if err != nil {
		http.Error(w, "Fehler beim Laden der Benutzer", http.StatusInternalServerError)
		return
	}

	// Aktive Sessions für zusätzliche Info laden
	activeSessions := services.GlobalAuth.GetActiveSessions()

	// Success message from URL parameter
	successMsg := ""
	switch r.URL.Query().Get("success") {
	case "user_created":
		successMsg = "Benutzer erfolgreich erstellt"
	case "user_updated":
		successMsg = "Benutzer erfolgreich aktualisiert"
	case "password_reset":
		successMsg = "Passwort erfolgreich zurückgesetzt"
	case "user_deactivated":
		successMsg = "Benutzer erfolgreich deaktiviert"
	case "user_reactivated":
		successMsg = "Benutzer erfolgreich reaktiviert"
	}

	tmpl := template.Must(LoadTemplateWithFuncs(adminUsersTemplateFuncMap(), "templates/layout.html", "templates/admin_users.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Benutzerverwaltung",
		"Users":             users,
		"ActiveSessions":    activeSessions,
		"Success":           successMsg,
		"RoleOptions":       models.GetAllRoles(),
		"PermissionCatalog": models.PermissionCatalog(),
	}))
}

// Helper functions

func showLoginWithError(w http.ResponseWriter, r *http.Request, errorMsg, redirectURL string) {
	data := map[string]interface{}{
		"Title":       "Anmeldung",
		"Error":       errorMsg,
		"RedirectURL": redirectURL,
		"Username":    r.FormValue("username"), // Benutzername beibehalten
	}
	addInitialCredentials(data)

	tmpl := template.Must(LoadTemplate("templates/login.html"))
	renderTemplate(w, r, tmpl, data)
}

func showProfileWithError(w http.ResponseWriter, r *http.Request, errorMsg string, session *services.Session) {
	user, _ := models.GetUserByID(session.UserID)
	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/profile.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title": "Profil",
		"User":  user,
		"Error": errorMsg,
	}))
}

// userChangeError nennt den Grund, wenn der letzte Administrator betroffen ist.
func userChangeError(err error, fallback string) string {
	if errors.Is(err, models.ErrLastActiveAdmin) {
		return "Der letzte aktive Administrator kann nicht deaktiviert oder herabgestuft werden"
	}
	log.Printf("ERROR: %s: %v", fallback, err)
	return fallback
}

func showUserEditWithError(w http.ResponseWriter, r *http.Request, user *models.User, errorMsg string) {
	tmpl := template.Must(LoadTemplateWithFuncs(adminUsersTemplateFuncMap(), "templates/layout.html", "templates/admin_user_edit.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Benutzer bearbeiten",
		"User":              user,
		"Error":             errorMsg,
		"RoleOptions":       models.GetAllRoles(),
		"PermissionCatalog": models.PermissionCatalog(),
	}))
}

func showUsersListWithError(w http.ResponseWriter, r *http.Request, errorMsg string) {
	users, _ := models.GetAllUsers()
	activeSessions := services.GlobalAuth.GetActiveSessions()

	tmpl := template.Must(LoadTemplateWithFuncs(adminUsersTemplateFuncMap(), "templates/layout.html", "templates/admin_users.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":          "Benutzerverwaltung",
		"Users":          users,
		"ActiveSessions": activeSessions,
		"Error":          errorMsg,
		// Eingaben beibehalten, außer dem Passwort
		"FormUsername":      r.FormValue("username"),
		"FormEmail":         r.FormValue("email"),
		"FormRole":          r.FormValue("role"),
		"RoleOptions":       models.GetAllRoles(),
		"PermissionCatalog": models.PermissionCatalog(),
	}))
}

// adminUsersTemplateFuncMap ergaenzt die Basis-Funcs (hasPerm, roleLabel,
// roleBadgeClass aus LoadTemplateWithFuncs) um die Helfer, die nur die
// Benutzerverwaltung braucht. "hasPermission" bleibt als Alias fuer
// bestehende Nutzungen in admin_users.html/admin_user_edit.html erhalten.
func adminUsersTemplateFuncMap() template.FuncMap {
	return template.FuncMap{
		"contains": func(s, substr string) bool {
			return strings.Contains(s, substr)
		},
		"add": func(a, b int) int {
			return a + b
		},
		"hasPermission": func(role, permission string) bool {
			return models.RoleHasPermission(role, permission)
		},
		"isBackoffice": func(role string) bool {
			return models.IsBackofficeRole(role)
		},
		"isLastActiveAdmin": models.IsLastActiveAdmin,
	}
}

// trustedProxyIPs wird erst beim ersten Request ausgewertet, damit auch
// Werte aus einer per loadEnvFiles() geladenen .env-Datei greifen.
var trustedProxyIPs = sync.OnceValue(loadTrustedProxyIPs)

func loadTrustedProxyIPs() map[string]bool {
	trusted := make(map[string]bool)
	raw := os.Getenv("TRUSTED_PROXY_IPS")
	if raw == "" {
		return trusted
	}
	for _, ip := range strings.Split(raw, ",") {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		parsed := net.ParseIP(ip)
		if parsed == nil {
			log.Printf("⚠️  TRUSTED_PROXY_IPS: %q ist keine IP-Adresse und wird ignoriert", ip)
			continue
		}
		trusted[parsed.String()] = true
	}
	return trusted
}

// remoteHost extrahiert den Host-Anteil aus RemoteAddr (ohne Port).
func remoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// getClientIP ermittelt die Adresse des Clients. Proxys hängen die Adresse ihres
// Gegenübers rechts an X-Forwarded-For an, alles links davon kann der Client
// selbst mitgeschickt haben. Maßgeblich ist deshalb der erste Eintrag von rechts,
// der kein vertrauenswürdiger Proxy ist.
func getClientIP(r *http.Request) string {
	directIP := remoteHost(r.RemoteAddr)
	if ip := net.ParseIP(directIP); ip != nil {
		directIP = ip.String() // einheitliche Schreibweise, z.B. ohne ::ffff:
	}

	// X-Forwarded-For / X-Real-IP nur vertrauen, wenn der direkte Peer ein
	// vertrauenswürdiger Proxy ist (via TRUSTED_PROXY_IPS konfiguriert).
	if trusted := trustedProxyIPs(); trusted[directIP] {
		// X-Real-IP zählt nur, wenn der Proxy kein X-Forwarded-For setzt, und
		// wird dann wie eine Kette mit einem Eintrag behandelt.
		chain := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
		if chain == "" {
			chain = r.Header.Get("X-Real-IP")
		}

		hops := strings.Split(chain, ",")
		for i := len(hops) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(hops[i]))
			if ip == nil {
				break
			}
			if !trusted[ip.String()] {
				return ip.String()
			}
		}
	}

	// Standard RemoteAddr verwenden
	return directIP
}
