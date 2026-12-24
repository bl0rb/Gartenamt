package handlers

import (
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
)

// writeAudit schreibt einen Audit-Eintrag und traegt dabei Akteur und
// Client-IP aus dem Request ein. Ohne den Akteur beantwortet das Log nur
// "was" und "wann", aber nie "wer". Die IP kommt aus getClientIP und
// beruecksichtigt damit TRUSTED_PROXY_IPS statt blind r.RemoteAddr zu nehmen.
func writeAudit(r *http.Request, aktion, beschreibung string, davor, danach interface{}) {
	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		writeAuditAs(r, nil, "", aktion, beschreibung, davor, danach)
		return
	}
	writeAuditAs(r, &session.UserID, session.Username, aktion, beschreibung, davor, danach)
}

// maxAuditUserAgent kürzt den vom Client frei wählbaren User-Agent: Einträge zur
// Anmeldung entstehen auch ohne Konto.
const maxAuditUserAgent = 512

// writeAuditAs nennt den Akteur ausdrücklich - für Ereignisse, bei denen die
// Anfrage keine passende Session trägt (Anmeldung, Abmeldung, Restore). Ohne
// userID bleibt der Eintrag unabhängig von der Benutzertabelle.
func writeAuditAs(r *http.Request, userID *int, username, aktion, beschreibung string, davor, danach interface{}) {
	userAgent := r.Header.Get("User-Agent")
	if len(userAgent) > maxAuditUserAgent {
		userAgent = strings.ToValidUTF8(userAgent[:maxAuditUserAgent], "")
	}

	entry := models.AuditLog{
		BenutzerID:   userID,
		Benutzer:     username,
		Aktion:       aktion,
		Beschreibung: beschreibung,
		DatenVorher:  davor,
		DatenNachher: danach,
		Zeitstempel:  time.Now(),
		IPAdresse:    getClientIP(r),
		UserAgent:    userAgent,
	}

	if err := entry.Save(); err != nil {
		log.Printf("⚠️  Audit-Eintrag %s konnte nicht gespeichert werden: %v", aktion, err)
	}
}
