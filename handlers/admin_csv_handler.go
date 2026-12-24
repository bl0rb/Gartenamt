package handlers

import (
	"fmt"
	"html/template"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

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
	renderBackupPage(w, r, nil)
}

// renderBackupPage zeigt die Backup-/CSV-Seite. importReport ist nur nach einem
// Import mit fehlerhaften Zeilen gesetzt: deren Meldungen können lang sein und
// Pächterdaten enthalten, sie gehören deshalb nicht in eine Redirect-URL.
func renderBackupPage(w http.ResponseWriter, r *http.Request, importReport *services.CSVImportReport) {
	csvService := services.NewCSVService()

	// Bestehende Export-/Backup-Dateien auflisten. Glob liefert Pfade inkl.
	// Verzeichnis-Präfix (z.B. "exports/foo.csv") - für die Download-Links im
	// Template (/admin/exports/{filename} bzw. /admin/backups/{filename}, je
	// ein einzelnes mux-Pfadsegment ohne Slash) wird nur der Dateiname benötigt.
	exportFiles := listFileNames("exports/*.csv")
	backupFiles := listFileNames("backups/*.kgbak")

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_backup.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":        "Backup & CSV Export/Import",
		"ExportFiles":  exportFiles,
		"BackupFiles":  backupFiles,
		"CSVService":   csvService,
		"Success":      r.URL.Query().Get("success"),
		"Error":        r.URL.Query().Get("error"),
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

func handleBackupPost(w http.ResponseWriter, r *http.Request) {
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

	// Erste Datei zum Download anbieten (normalerweise wäre das ein ZIP)
	filePath := filepath.Join("exports", fileName)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+fileName)
	http.ServeFile(w, r, filePath)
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

	// Datei zum Download anbieten
	filePath := filepath.Join("exports", fileName)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+fileName)
	http.ServeFile(w, r, filePath)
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
		renderBackupPage(w, r, report)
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
		http.Error(w, "Fehler beim Erstellen des Backups: "+err.Error(), http.StatusInternalServerError)
		return
	}

	writeAudit(r, "BACKUP_ERSTELLT", "Datenbank-Backup erstellt: "+backupFile, nil, nil)

	// Backup zum Download anbieten
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+backupFile)
	http.ServeFile(w, r, "backups/"+backupFile)
}

func handleDatabaseRestore(w http.ResponseWriter, r *http.Request) {
	file, fileHeader, err := r.FormFile("backup_file")
	if err != nil {
		http.Error(w, "Fehler beim Datei-Upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	if filepath.Ext(fileHeader.Filename) != ".kgbak" {
		http.Redirect(w, r, "/admin/backup?error=ungueltiges_backup_format", http.StatusSeeOther)
		return
	}

	if err := os.MkdirAll("backups", 0755); err != nil {
		http.Redirect(w, r, "/admin/backup?error=restore_failed", http.StatusSeeOther)
		return
	}

	tmpPath := filepath.Join("backups", "upload_restore_tmp.kgbak")
	if err := saveUploadedFile(tmpPath, file); err != nil {
		http.Redirect(w, r, "/admin/backup?error=restore_failed", http.StatusSeeOther)
		return
	}
	defer os.Remove(tmpPath)

	if err := models.RestoreEncryptedDatabaseBackup(tmpPath); err != nil {
		writeAudit(r, "BACKUP_RESTORE_FEHLGESCHLAGEN",
			"Wiederherstellung aus "+fileHeader.Filename+" fehlgeschlagen: "+err.Error(),
			map[string]interface{}{"dateiname": fileHeader.Filename}, nil)
		http.Redirect(w, r, "/admin/backup?error=restore_failed", http.StatusSeeOther)
		return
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
		"Datenbank aus Backup "+fileHeader.Filename+" wiederhergestellt",
		map[string]interface{}{"dateiname": fileHeader.Filename, "dateigröße": fileHeader.Size}, nil)

	middleware.ClearSessionCookie(w)
	http.Redirect(w, r, "/login?message=restore", http.StatusSeeOther)
}

func handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	file, fileHeader, err := r.FormFile("backup_file")
	if err != nil {
		http.Error(w, "Fehler beim Datei-Upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	if filepath.Ext(fileHeader.Filename) != ".kgbak" {
		http.Redirect(w, r, "/admin/backup?error=ungueltiges_backup_format", http.StatusSeeOther)
		return
	}

	if err := os.MkdirAll("backups", 0755); err != nil {
		http.Redirect(w, r, "/admin/backup?error=verify_failed", http.StatusSeeOther)
		return
	}

	tmpPath := filepath.Join("backups", "upload_verify_tmp.kgbak")
	if err := saveUploadedFile(tmpPath, file); err != nil {
		http.Redirect(w, r, "/admin/backup?error=verify_failed", http.StatusSeeOther)
		return
	}
	defer os.Remove(tmpPath)

	report, err := models.VerifyEncryptedBackup(tmpPath)
	if err != nil {
		http.Redirect(w, r, "/admin/backup?error=verify_failed", http.StatusSeeOther)
		return
	}

	writeAudit(r, "BACKUP_GEPRUEFT",
		"Backup "+fileHeader.Filename+" geprüft: "+report.Details,
		nil, map[string]interface{}{"pruefsumme": report.Checksum, "fingerprint": report.KeyFingerprint})

	http.Redirect(w, r, "/admin/backup?success=verify&verify_info="+url.QueryEscape(report.Details), http.StatusSeeOther)
}

func saveUploadedFile(path string, file multipart.File) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := out.ReadFrom(file); err != nil {
		return err
	}
	return nil
}

// AdminExportDownloadHandler liefert eine zuvor erstellte CSV-Export-Datei
// aus dem exports/-Verzeichnis aus (nur Dateiname, kein Pfad-Traversal möglich).
func AdminExportDownloadHandler(w http.ResponseWriter, r *http.Request) {
	fileName := filepath.Base(mux.Vars(r)["filename"])
	if fileName == "." || fileName == ".." || filepath.Ext(fileName) != ".csv" {
		http.Error(w, "Ungültiger Dateiname", http.StatusBadRequest)
		return
	}

	filePath := filepath.Join("exports", fileName)
	if _, err := os.Stat(filePath); err != nil {
		http.Error(w, "Export nicht gefunden", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+fileName)
	http.ServeFile(w, r, filePath)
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
