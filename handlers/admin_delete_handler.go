package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/bl0rb/gartenamt/models"

	"github.com/gorilla/mux"
)

func AdminParzellenVerwaltungHandler(w http.ResponseWriter, r *http.Request) {

	parzellen, err := models.GetAllParzellenMitStatistiken()
	if err != nil {
		log.Printf("ERROR: Fehler beim Laden der Parzellen: %v", err)
		http.Error(w, "Fehler beim Laden der Parzellen: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_parzellen_verwalten.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":     "Parzellenstruktur",
		"Parzellen": parzellen,
	}))
}

func AdminProtokollVerwaltungHandler(w http.ResponseWriter, r *http.Request) {

	// Alle Inspektionen laden
	inspektionen, err := models.GetAllInspektionen()
	if err != nil {
		log.Printf("ERROR: Fehler beim Laden der Inspektionen: %v", err)
		http.Error(w, "Fehler beim Laden der Inspektionen: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Alle Wertermittlungen laden
	wertermittlungen, err := models.GetAllWertermittlungen()
	if err != nil {
		log.Printf("ERROR: Fehler beim Laden der Wertermittlungen: %v", err)
		http.Error(w, "Fehler beim Laden der Wertermittlungen: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_protokolle_verwalten.html"))
	data := map[string]interface{}{
		"Title":            "Protokolle",
		"Inspektionen":     inspektionen,
		"Wertermittlungen": wertermittlungen,
	}
	renderTemplate(w, r, tmpl, AddSessionToData(r, data))
}

// httpLoeschfehler meldet ein gescheitertes Löschen: 404, wenn es den Datensatz
// nicht (mehr) gibt, sonst 500 mit der Ursache.
func httpLoeschfehler(w http.ResponseWriter, r *http.Request, err error, nichtGefunden string) {
	if lesefehler(err) == nil {
		http.Error(w, nichtGefunden, http.StatusNotFound)
		return
	}
	log.Printf("ERROR: %s: %v", r.URL.Path, err)
	http.Error(w, "Fehler beim Löschen: "+err.Error(), http.StatusInternalServerError)
}

// AdminInspektionLoeschenHandler - Einzelne Inspektion löschen
func AdminInspektionLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}

	vars := mux.Vars(r)
	id, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige Inspektions-ID", http.StatusBadRequest)
		return
	}

	// Sicherheitscheck: Bestätigung erforderlich
	if r.FormValue("bestaetigung") != "LOESCHEN" {
		http.Error(w, "Bestätigung 'LOESCHEN' erforderlich", http.StatusBadRequest)
		return
	}

	// Inspektion laden für Audit-Log
	inspektion, err := models.GetInspektionByID(id)
	if err != nil {
		httpLadefehler(w, r, err, "Inspektion nicht gefunden")
		return
	}

	// Verknüpfte Wertermittlungen laden, damit der Audit-Eintrag sie festhält
	wertermittlungen, err := models.GetWertermittlungenByInspektionID(id)
	if err != nil {
		httpLadefehler(w, r, err, "")
		return
	}

	// Der Dialog nennt die Zahl der Wertermittlungen, die mitgelöscht werden.
	// Fehlt die Angabe, gilt sie als 0.
	angekuendigt, _ := strconv.Atoi(r.FormValue("wertermittlungen"))
	geloescht, err := models.DeleteInspektion(id, angekuendigt)
	if errors.Is(err, models.ErrAbweichendeWertermittlungen) {
		RenderErrorPage(w, r, http.StatusConflict, "Nicht gelöscht",
			fmt.Sprintf("Mit der Inspektion sind inzwischen %d Wertermittlungen verknüpft, bestätigt waren %d. Es wurde nichts gelöscht. Bitte laden Sie die Übersicht neu und bestätigen Sie noch einmal.", len(wertermittlungen), angekuendigt), "/protokolle")
		return
	}
	if err != nil {
		httpLoeschfehler(w, r, err, "Inspektion nicht gefunden")
		return
	}

	beschreibung := fmt.Sprintf("Inspektion ID %d für Parzelle %d gelöscht", id, inspektion.ParzelleID)
	var davor interface{} = inspektion
	if geloescht.Wertermittlungen > 0 {
		beschreibung += fmt.Sprintf(" samt %d verknüpften Wertermittlungen (Summe %.2f €)", geloescht.Wertermittlungen, geloescht.WertermittlungenWert)
		davor = map[string]interface{}{"inspektion": inspektion, "wertermittlungen": wertermittlungen}
	}
	writeAudit(r, "INSPEKTION_GELOESCHT", beschreibung, davor, nil)

	http.Redirect(w, r, "/protokolle?success=inspektion_geloescht", http.StatusSeeOther)
}

// AdminWertermittlungLoeschenHandler - Einzelne Wertermittlung löschen
func AdminWertermittlungLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}

	vars := mux.Vars(r)
	id, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige Wertermittlungs-ID", http.StatusBadRequest)
		return
	}

	// Sicherheitscheck: Bestätigung erforderlich
	if r.FormValue("bestaetigung") != "LOESCHEN" {
		http.Error(w, "Bestätigung 'LOESCHEN' erforderlich", http.StatusBadRequest)
		return
	}

	// Wertermittlung laden für Audit-Log
	wertermittlung, err := models.GetWertermittlungByID(id)
	if err != nil {
		httpLadefehler(w, r, err, "Wertermittlung nicht gefunden")
		return
	}

	auditBeschreibung := fmt.Sprintf("Wertermittlung ID %d für Parzelle %d gelöscht (Wert: %.2f €)", id, wertermittlung.ParzelleID, wertermittlung.GesamtWert)

	// Wertermittlung löschen
	if err := models.DeleteWertermittlung(id); err != nil {
		http.Error(w, "Fehler beim Löschen: "+err.Error(), http.StatusInternalServerError)
		return
	}

	writeAudit(r, "WERTERMITTLUNG_GELOESCHT", auditBeschreibung, wertermittlung, nil)

	http.Redirect(w, r, "/protokolle?success=wertermittlung_geloescht", http.StatusSeeOther)
}

// AdminAuditLogHandler - Audit-Log anzeigen
func AdminAuditLogHandler(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 1000 {
			limit = l
		}
	}

	auditLogs, err := models.GetAuditLogs(limit)
	if err != nil {
		http.Error(w, "Fehler beim Laden des Audit-Logs: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_audit_log.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":     "Audit-Log",
		"AuditLogs": auditLogs,
		"Limit":     limit,
	}))
}

// AdminSystemInfoHandler - System-Informationen und Statistiken
func AdminSystemInfoHandler(w http.ResponseWriter, r *http.Request) {
	revealedBackupKey := ""
	keySuccess := r.URL.Query().Get("key_success")
	keyError := r.URL.Query().Get("key_error")

	if r.Method == "POST" {
		action := r.FormValue("action")
		switch action {
		case "reveal_backup_key":
			// Wer den Schlüssel gesehen hat, muss nachvollziehbar sein - der
			// Zähler allein sagt nur, wie oft. Ohne Audit-Eintrag gibt es
			// deshalb keine Anzeige.
			fullKey, _, err := models.RevealBackupKey(newAuditEntry(r, "Backup-Schlüssel im Klartext angezeigt"))
			switch {
			case errors.Is(err, models.ErrRevealLimit):
				keyError = "reveal_limit"
				writeAudit(r, "BACKUP_SCHLUESSEL_ANZEIGE_ABGELEHNT",
					"Anzeige des Backup-Schlüssels abgelehnt: Anzeigelimit erreicht", nil, nil)
			case err != nil:
				log.Printf("ERROR: Backup-Schlüssel konnte nicht angezeigt werden: %v", err)
				keyError = "reveal_failed"
				writeAudit(r, "BACKUP_SCHLUESSEL_ANZEIGE_FEHLGESCHLAGEN",
					"Anzeige des Backup-Schlüssels fehlgeschlagen: "+err.Error(), nil, nil)
			default:
				revealedBackupKey = fullKey
				keySuccess = "revealed"
			}
		case "ack_backup_key":
			if err := models.AcknowledgeBackupKeySaved(newAuditEntry(r, "Backup-Schlüssel als gesichert bestätigt")); err != nil {
				log.Printf("ERROR: Bestätigung des Backup-Schlüssels konnte nicht gespeichert werden: %v", err)
				http.Redirect(w, r, "/admin/system-info?key_error=ack_failed", http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, "/admin/system-info?key_success=acknowledged", http.StatusSeeOther)
			return
		default:
			http.Redirect(w, r, "/admin/system-info?key_error=invalid_action", http.StatusSeeOther)
			return
		}
	}

	systemInfo, err := models.GetSystemInfo()
	if err != nil {
		log.Printf("ERROR: Systeminformationen konnten nicht geladen werden: %v", err)
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Systeminformationen konnten nicht geladen werden.", "/admin")
		return
	}
	appMeta := getApplicationMetadata()
	backupKeyState, err := models.GetBackupKeyState()
	if err != nil {
		log.Printf("ERROR: Status des Backup-Schlüssels konnte nicht geladen werden: %v", err)
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Der Status des Backup-Schlüssels konnte nicht geladen werden.", "/admin")
		return
	}

	funcMap := template.FuncMap{
		"divMB": func(size int64) float64 {
			return float64(size) / (1024 * 1024)
		},
	}

	tmpl := template.Must(LoadTemplateWithFuncs(funcMap, "templates/layout.html", "templates/admin_system_info.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":          "System-Information",
		"SystemInfo":     systemInfo,
		"AppMeta":        appMeta,
		"BackupKeyState": backupKeyState,
		"BackupKey":      revealedBackupKey,
		"KeySuccess":     keySuccess,
		"KeyError":       keyError,
	}))
}

func getApplicationMetadata() map[string]string {
	metadata := map[string]string{
		"Version":   readApplicationVersion(),
		"BuildTime": "Unbekannt",
		"Revision":  "Unbekannt",
		"GoVersion": runtime.Version(),
		"Platform":  runtime.GOOS + "/" + runtime.GOARCH,
	}

	if buildInfo, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range buildInfo.Settings {
			switch setting.Key {
			case "vcs.revision":
				if setting.Value != "" {
					metadata["Revision"] = setting.Value
				}
			case "vcs.time":
				if setting.Value != "" {
					metadata["BuildTime"] = setting.Value
				}
			}
		}
	}

	if metadata["BuildTime"] == "Unbekannt" {
		if executablePath, err := os.Executable(); err == nil {
			if executableInfo, statErr := os.Stat(executablePath); statErr == nil {
				metadata["BuildTime"] = executableInfo.ModTime().Format("02.01.2006 15:04:05")
			}
		}
	}

	return metadata
}

// AppVersion kann beim Release-Build per ldflags gesetzt werden:
//
//	go build -ldflags "-X github.com/bl0rb/gartenamt/handlers.AppVersion=1.2.3"
//
// Ohne Einbettung wird als Fallback die VERSION-Datei gelesen (Entwicklung).
var AppVersion = ""

// Backups tragen dieselbe Versionsangabe wie die Systeminfo.
func init() {
	models.AppVersion = readApplicationVersion
}

func readApplicationVersion() string {
	if AppVersion != "" {
		return AppVersion
	}

	content, err := os.ReadFile("VERSION")
	if err != nil {
		return "Unbekannt"
	}

	version := strings.TrimSpace(string(content))
	if version == "" {
		return "Unbekannt"
	}

	return version
}

// AdminParzellenLoeschenHandler - Parzellen mit Sicherheitsabfrage löschen (nur POST,
// die Bestätigung erfolgt über den Modal-Dialog in der Parzellenstruktur-Verwaltung)
func AdminParzellenLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige Parzellen-ID", http.StatusBadRequest)
		return
	}

	// Sicherheitscheck: Bestätigung erforderlich
	if r.FormValue("bestaetigung") != "LOESCHEN" {
		http.Error(w, "Bestätigung erforderlich", http.StatusBadRequest)
		return
	}

	// Parzelle vor dem Löschen laden, damit der Audit-Eintrag den Stand festhält
	parzelle, err := models.GetParzelleByID(id)
	if err != nil {
		httpLadefehler(w, r, err, "Parzelle nicht gefunden")
		return
	}

	// Parzelle und alle abhängigen Daten löschen
	geloescht, err := models.DeleteParzelle(id)
	if err != nil {
		httpLoeschfehler(w, r, err, "Parzelle nicht gefunden")
		return
	}

	writeAudit(r, "PARZELLE_GELOESCHT",
		fmt.Sprintf("Parzelle %s (ID %d) gelöscht samt %d Inspektionen, %d Wertermittlungen (Summe %.2f €), %d Wassereinträgen (Kosten %.2f €) und %d Stromeinträgen (Kosten %.2f €)",
			parzelle.Nummer, id, geloescht.Inspektionen, geloescht.Wertermittlungen, geloescht.WertermittlungenWert,
			geloescht.Wasser, geloescht.WasserKosten, geloescht.Strom, geloescht.StromKosten),
		map[string]interface{}{"parzelle": parzelle, "abhaengige_daten": geloescht}, nil)

	http.Redirect(w, r, "/admin/parzellenstruktur?success=parzelle_geloescht", http.StatusSeeOther)
}
