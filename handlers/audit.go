package handlers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"sort"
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
	entry := newAuditEntry(r, beschreibung)
	entry.BenutzerID, entry.Benutzer = userID, username
	entry.Aktion, entry.DatenVorher, entry.DatenNachher = aktion, davor, danach

	if err := entry.Save(); err != nil {
		log.Printf("⚠️  Audit-Eintrag %s konnte nicht gespeichert werden: %v", aktion, err)
	}
}

// newAuditEntry füllt Akteur und Herkunft aus der Anfrage. Vorgänge, die ihren
// Audit-Eintrag in derselben Transaktion schreiben, bekommen ihn übergeben.
func newAuditEntry(r *http.Request, beschreibung string) models.AuditLog {
	userAgent := r.Header.Get("User-Agent")
	if len(userAgent) > maxAuditUserAgent {
		userAgent = strings.ToValidUTF8(userAgent[:maxAuditUserAgent], "")
	}

	entry := models.AuditLog{
		Beschreibung: beschreibung,
		Zeitstempel:  time.Now(),
		IPAdresse:    getClientIP(r),
		UserAgent:    userAgent,
	}
	if session := middleware.GetSessionFromContext(r.Context()); session != nil {
		entry.BenutzerID, entry.Benutzer = &session.UserID, session.Username
	}
	return entry
}

// auditAenderungen beschreibt, welche Felder sich zwischen zwei Datensätzen
// geändert haben, mit altem und neuem Wert. Die Audit-Seite zeigt nur die
// Beschreibung an, nicht die gespeicherten Vorher-/Nachher-Daten.
func auditAenderungen(davor, danach interface{}) string {
	alt, neu := auditFelder(davor), auditFelder(danach)
	if neu == nil {
		return "neue Werte nicht lesbar"
	}
	var aenderungen []string
	for feld, wert := range neu {
		switch feld {
		case "id", "erstellt_am", "created_at", "updated_at":
			continue
		}
		if !reflect.DeepEqual(alt[feld], wert) {
			aenderungen = append(aenderungen, fmt.Sprintf("%s: %s → %s", feld, auditWert(alt[feld]), auditWert(wert)))
		}
	}
	if len(aenderungen) == 0 {
		return "keine Änderung"
	}
	sort.Strings(aenderungen)
	return strings.Join(aenderungen, "; ")
}

func auditFelder(daten interface{}) map[string]interface{} {
	var felder map[string]interface{}
	text, err := json.Marshal(daten)
	if err == nil {
		err = json.Unmarshal(text, &felder)
	}
	if err != nil {
		log.Printf("ERROR: Audit-Daten nicht lesbar: %v", err)
	}
	return felder
}

func auditWert(wert interface{}) string {
	switch wert {
	case nil, "":
		return "(leer)"
	case true:
		return "ja"
	case false:
		return "nein"
	}
	return fmt.Sprint(wert)
}
