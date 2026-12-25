package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/gorilla/mux"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

// AdminBackupHandler - Erweitert für CSV Export/Import
func AdminBackupHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		handleBackupPost(w, r)
		return
	}

	// GET - Backup/CSV Interface anzeigen
	renderBackupPage(w, r, nil, "")
}

// renderBackupPage zeigt die Backup-/CSV-Seite. importReport ist nur nach einem
// Import mit fehlerhaften Zeilen gesetzt, fehler nach einer gescheiterten
// Aktion: Die Meldungen können lang sein und Pächterdaten enthalten, sie
// gehören deshalb nicht in eine Redirect-URL.
func renderBackupPage(w http.ResponseWriter, r *http.Request, importReport *services.CSVImportReport, fehler string) {
	csvService := services.NewCSVService()

	// Bestehende Export-/Backup-Dateien auflisten. Glob liefert Pfade inkl.
	// Verzeichnis-Präfix (z.B. "exports/foo.csv") - für die Download-Links im
	// Template (/admin/exports/{filename} bzw. /admin/backups/{filename}, je
	// ein einzelnes mux-Pfadsegment ohne Slash) wird nur der Dateiname benötigt.
	exportFiles := append(listFileNames("exports/*.csv"), listFileNames("exports/*.zip")...)
	backupFiles := listFileNames("backups/*.kgbak")

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_backup.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":        "Backup & CSV Export/Import",
		"ExportFiles":  exportFiles,
		"BackupFiles":  backupFiles,
		"CSVService":   csvService,
		"Success":      r.URL.Query().Get("success"),
		"Error":        fehler,
		"Table":        r.URL.Query().Get("table"),
		"ImportInfo":   r.URL.Query().Get("import_info"),
		"VerifyInfo":   r.URL.Query().Get("verify_info"),
		"ImportReport": importReport,
	}))
}

// listFileNames globbt ein Verzeichnis und liefert nur die Basename-Liste
// (ohne Verzeichnis-Präfix) - für Download-Links, deren Route den Dateinamen
// als einzelnes mux-Pfadsegment erwartet.
func listFileNames(pattern string) []string {
	matches, _ := filepath.Glob(pattern)
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	return names
}

// backupUploadDauer begrenzt Upload und Verarbeitung eines Backups. Die
// allgemeinen Fristen des Servers sind für große Dateien im WLAN zu kurz.
const backupUploadDauer = 30 * time.Minute

// maxUploadImSpeicher entspricht dem Vorgabewert von net/http.
const maxUploadImSpeicher = 32 << 20

func handleBackupPost(w http.ResponseWriter, r *http.Request) {
	// Erst hier, hinter der Anmeldung, darf eine Anfrage länger dauern. Einen
	// ResponseWriter ohne Fristen (Tests) stört das nicht.
	frist := time.Now().Add(backupUploadDauer)
	verbindung := http.NewResponseController(w)
	if err := errors.Join(verbindung.SetReadDeadline(frist), verbindung.SetWriteDeadline(frist)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Printf("Frist für den Upload konnte nicht verlängert werden: %v", err)
	}

	// Größere Dateien landen in Zwischendateien statt im Speicher. Der Server
	// räumt sie nur für die ursprüngliche Anfrage auf, RequireAuth reicht aber
	// eine Kopie weiter.
	err := r.ParseMultipartForm(maxUploadImSpeicher)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	var zuGross *http.MaxBytesError
	switch {
	case errors.As(err, &zuGross):
		http.Error(w, "Anfrage zu groß", http.StatusRequestEntityTooLarge)
		return
	case err != nil && !errors.Is(err, http.ErrNotMultipart):
		log.Printf("ERROR: Upload auf der Backup-Seite: %v", err)
		renderBackupPage(w, r, nil, "Die Datei wurde nicht vollständig übertragen. Bitte versuchen Sie es erneut.")
		return
	}

	action := r.FormValue("action")

	switch action {
	case "csv_export_all":
		handleCSVExportAll(w, r)
	case "csv_export_single":
		handleCSVExportSingle(w, r)
	case "csv_import":
		handleCSVImport(w, r)
	case "database_backup":
		handleDatabaseBackup(w, r)
	case "database_restore":
		handleDatabaseRestore(w, r)
	case "database_verify":
		handleBackupVerify(w, r)
	default:
		http.Error(w, "Unbekannte Aktion", http.StatusBadRequest)
	}
}

func handleCSVExportAll(w http.ResponseWriter, r *http.Request) {
	csvService := services.NewCSVService()

	log.Println("Starte vollständigen CSV-Export...")
	fileName, err := csvService.ExportAllData()
	if err != nil {
		http.Error(w, "Fehler beim CSV-Export: "+err.Error(), http.StatusInternalServerError)
		return
	}

	writeAudit(r, "CSV_EXPORT_KOMPLETT", "Vollständiger CSV-Export erstellt: "+fileName, nil, nil)

	serveExport(w, r, fileName)
}

func handleCSVExportSingle(w http.ResponseWriter, r *http.Request) {
	tableName := r.FormValue("table")
	if tableName == "" {
		http.Error(w, "Tabellen-Name erforderlich", http.StatusBadRequest)
		return
	}

	csvService := services.NewCSVService()

	var fileName string
	var err error

	switch tableName {
	case "parzellen":
		fileName, err = csvService.ExportParzellen()
	case "wertermittlungen":
		fileName, err = csvService.ExportWertermittlungen()
	case "obstarten":
		fileName, err = csvService.ExportObstarten()
	case "zieranpflanzungen":
		fileName, err = csvService.ExportZieranpflanzungen()
	case "bauindex":
		fileName, err = csvService.ExportBauindex()
	default:
		http.Error(w, "Unbekannte Tabelle: "+tableName, http.StatusBadRequest)
		return
	}

	if err != nil {
		http.Error(w, "Fehler beim CSV-Export: "+err.Error(), http.StatusInternalServerError)
		return
	}

	writeAudit(r, "CSV_EXPORT_"+tableName,
		fmt.Sprintf("CSV-Export für %s erstellt: %s", tableName, fileName), nil, nil)

	serveExport(w, r, fileName)
}

func handleCSVImport(w http.ResponseWriter, r *http.Request) {
	tableName := r.FormValue("table")
	if tableName == "" {
		http.Error(w, "Tabellen-Name erforderlich", http.StatusBadRequest)
		return
	}

	// File Upload verarbeiten
	file, fileHeader, err := r.FormFile("csv_file")
	if err != nil {
		http.Error(w, "Fehler beim Datei-Upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Dateigröße prüfen (max 10MB)
	if fileHeader.Size > 10*1024*1024 {
		http.Error(w, "Datei zu groß (max. 10MB)", http.StatusBadRequest)
		return
	}

	// Dateiendung prüfen
	if filepath.Ext(fileHeader.Filename) != ".csv" {
		http.Error(w, "Nur CSV-Dateien erlaubt", http.StatusBadRequest)
		return
	}

	csvService := services.NewCSVService()

	log.Printf("Starte CSV-Import für Tabelle %s aus Datei %s", tableName, fileHeader.Filename)
	report, err := csvService.ImportFromFile(fileHeader, tableName)
	if err != nil {
		log.Printf("CSV-Import-Fehler: %v", err)
		http.Error(w, "Fehler beim CSV-Import: "+err.Error(), http.StatusInternalServerError)
		return
	}

	healthReport, healthErr := csvService.VerifyCSVHealth()
	healthNote := ""
	if healthErr != nil {
		log.Printf("ERROR: Prüfung nach dem CSV-Import fehlgeschlagen: %v", healthErr)
		healthNote = "Prüfung fehlgeschlagen"
	} else {
		healthNote = healthReport.ForeignKeyMsg
	}

	writeAudit(r, "CSV_IMPORT_"+tableName,
		fmt.Sprintf("CSV-Import für %s aus Datei %s (%d importiert, %d fehlerhaft)", tableName, fileHeader.Filename, report.ImportedRows, report.ErrorRows),
		map[string]interface{}{
			"dateiname":  fileHeader.Filename,
			"dateigröße": fileHeader.Size,
			"tabelle":    tableName,
			"report":     report,
			"health":     healthNote,
		}, nil)

	if report.ErrorRows > 0 {
		renderBackupPage(w, r, report, "")
		return
	}

	// Erfolgs-Redirect
	info := fmt.Sprintf("%d importiert", report.ImportedRows)
	http.Redirect(w, r, "/admin/backup?success=import&table="+url.QueryEscape(tableName)+"&import_info="+url.QueryEscape(info), http.StatusSeeOther)
}

func handleDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	// Bestehende Datenbank-Backup-Funktionalität
	backupFile, err := models.CreateDatabaseBackup()
	if err != nil {
		log.Printf("ERROR: Backup: %v", err)
		renderBackupPage(w, r, nil, "Das Backup konnte nicht erstellt werden: "+err.Error())
		return
	}

	writeAudit(r, "BACKUP_ERSTELLT", "Datenbank-Backup erstellt: "+backupFile, nil, nil)

	// Backup zum Download anbieten
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+backupFile)
	http.ServeFile(w, r, "backups/"+backupFile)
}

// restoreWartezeit begrenzt, wie lange ein Restore auf laufende Anfragen wartet
// und die Anwendung dabei neue abweist.
var restoreWartezeit = 30 * time.Second

func handleDatabaseRestore(w http.ResponseWriter, r *http.Request) {
	backup, name, err := verifyUploadedBackup(r)
	if err != nil {
		restoreFehlgeschlagen(w, r, name, err)
		return
	}
	defer backup.Close()

	err = middleware.RunExclusive(r.Context(), restoreWartezeit, func() error {
		sicherung, err := models.RestoreEncryptedDatabaseBackup(backup)
		if err != nil {
			return err
		}

		// Die Sitzungen verweisen auf Konten der ersetzten Datenbank: unter
		// derselben ID kann dort jemand anderes stehen, mit einer anderen Rolle.
		services.GlobalAuth.InvalidateAllSessions()

		// Ein Restore ersetzt die gesamte Datenbank samt Benutzertabelle - das ist
		// der eingriffsstärkste Vorgang der Anwendung und gehört ins Protokoll. Der
		// Akteur steht nur mit Namen darin, seine ID gilt in der neuen Datenbank nicht.
		username := ""
		if session := middleware.GetSessionFromContext(r.Context()); session != nil {
			username = session.Username
		}
		writeAuditAs(r, nil, username, "BACKUP_WIEDERHERGESTELLT",
			"Datenbank aus Backup "+name+" wiederhergestellt, bisheriger Stand gesichert in "+sicherung,
			map[string]interface{}{"dateiname": name, "sicherheitskopie": sicherung}, nil)
		return nil
	})
	if err != nil {
		restoreFehlgeschlagen(w, r, name, err)
		return
	}

	middleware.ClearSessionCookie(w)
	http.Redirect(w, r, "/login?message=restore", http.StatusSeeOther)
}

func restoreFehlgeschlagen(w http.ResponseWriter, r *http.Request, name string, err error) {
	log.Printf("ERROR: Wiederherstellung aus %q: %v", name, err)
	models.RecordFailedRestore(name, err)
	writeAudit(r, "BACKUP_RESTORE_FEHLGESCHLAGEN",
		"Wiederherstellung aus "+name+" fehlgeschlagen: "+err.Error(),
		map[string]interface{}{"dateiname": name}, nil)
	renderBackupPage(w, r, nil, "Die Datenbank wurde nicht wiederhergestellt. "+err.Error())
}

func handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	report, name, err := verifyUploadedBackup(r)
	if err != nil {
		log.Printf("ERROR: Prüfung von Backup %q: %v", name, err)
		writeAudit(r, "BACKUP_PRUEFUNG_FEHLGESCHLAGEN", "Prüfung von Backup "+name+" fehlgeschlagen: "+err.Error(), nil, nil)
		renderBackupPage(w, r, nil, "Backup-Prüfung fehlgeschlagen. "+err.Error())
		return
	}
	report.Close()

	writeAudit(r, "BACKUP_GEPRUEFT",
		"Backup "+name+" geprüft: "+report.Details,
		nil, map[string]interface{}{"pruefsumme": report.Checksum, "fingerprint": report.KeyFingerprint})

	http.Redirect(w, r, "/admin/backup?success=verify&verify_info="+url.QueryEscape(report.Details), http.StatusSeeOther)
}

// verifyUploadedBackup entschlüsselt und prüft die hochgeladene Backup-Datei.
// Der Fehlertext ist für die Oberfläche bestimmt.
func verifyUploadedBackup(r *http.Request) (*models.BackupVerificationResult, string, error) {
	file, fileHeader, err := r.FormFile("backup_file")
	if err != nil {
		return nil, "(ohne Datei)", errors.New("Bitte wählen Sie eine Backup-Datei aus.")
	}
	defer file.Close()

	if filepath.Ext(fileHeader.Filename) != ".kgbak" {
		return nil, fileHeader.Filename, errors.New("Backup-Dateien haben die Endung .kgbak.")
	}
	backup, err := models.VerifyEncryptedBackup(file, fileHeader.Size, fileHeader.Filename)
	return backup, fileHeader.Filename, err
}

// serveExport liefert eine Datei aus dem exports/-Verzeichnis als Download aus.
func serveExport(w http.ResponseWriter, r *http.Request, fileName string) {
	contentType := "text/csv; charset=utf-8"
	if filepath.Ext(fileName) == ".zip" {
		contentType = "application/zip"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "attachment; filename="+fileName)
	http.ServeFile(w, r, filepath.Join("exports", fileName))
}

// AdminExportDownloadHandler liefert eine zuvor erstellte Export-Datei
// aus dem exports/-Verzeichnis aus (nur Dateiname, kein Pfad-Traversal möglich).
func AdminExportDownloadHandler(w http.ResponseWriter, r *http.Request) {
	fileName := filepath.Base(mux.Vars(r)["filename"])
	if ext := filepath.Ext(fileName); fileName == "." || fileName == ".." || ext != ".csv" && ext != ".zip" {
		http.Error(w, "Ungültiger Dateiname", http.StatusBadRequest)
		return
	}

	if _, err := os.Stat(filepath.Join("exports", fileName)); err != nil {
		http.Error(w, "Export nicht gefunden", http.StatusNotFound)
		return
	}
	serveExport(w, r, fileName)
}

// exportDateiname erlaubt genau die Namen, die der Export vergibt: keine
// Verzeichnisse, keine weiteren Punkte.
var exportDateiname = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(csv|zip)$`)

// AdminExportDeleteHandler löscht eine einzelne Export-Datei. Exporte enthalten
// Pächterdaten im Klartext; automatisch gelöscht werden sie nicht.
func AdminExportDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}
	fileName := mux.Vars(r)["filename"]
	if !exportDateiname.MatchString(fileName) {
		http.Error(w, "Ungültiger Dateiname", http.StatusBadRequest)
		return
	}

	filePath := filepath.Join("exports", fileName)
	if info, err := os.Lstat(filePath); err != nil || !info.Mode().IsRegular() {
		http.Error(w, "Export nicht gefunden", http.StatusNotFound)
		return
	}
	if err := os.Remove(filePath); err != nil {
		log.Printf("ERROR: Export %s: %v", fileName, err)
		http.Error(w, "Der Export konnte nicht gelöscht werden", http.StatusInternalServerError)
		return
	}

	writeAudit(r, "EXPORT_GELOESCHT", "Exportdatei gelöscht: "+fileName, nil, nil)
	http.Redirect(w, r, "/admin/backup?success=export_geloescht", http.StatusSeeOther)
}

// AdminBackupDownloadHandler liefert eine zuvor erstellte verschlüsselte
// Backup-Datei (.kgbak) aus dem backups/-Verzeichnis aus. Übernimmt exakt
// das Sicherheitsmuster von AdminExportDownloadHandler (Filename-Validierung
// gegen Path-Traversal, nur Dateien aus dem Backup-Verzeichnis).
func AdminBackupDownloadHandler(w http.ResponseWriter, r *http.Request) {
	fileName := filepath.Base(mux.Vars(r)["filename"])
	if fileName == "." || fileName == ".." || filepath.Ext(fileName) != ".kgbak" {
		http.Error(w, "Ungültiger Dateiname", http.StatusBadRequest)
		return
	}

	filePath := filepath.Join("backups", fileName)
	if _, err := os.Stat(filePath); err != nil {
		http.Error(w, "Backup nicht gefunden", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+fileName)
	http.ServeFile(w, r, filePath)
}
