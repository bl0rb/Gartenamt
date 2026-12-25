package models

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/securestore"

	_ "github.com/mattn/go-sqlite3"
)

// AppVersion liefert die Programmversion für das Backup-Manifest. Das Paket
// handlers setzt sie, dort liegt die per ldflags eingebettete Versionsangabe.
var AppVersion = func() string { return "unknown" }

type BackupManifest struct {
	Version        int    `json:"version"`
	CreatedAt      string `json:"created_at"`
	Algorithm      string `json:"algorithm"`
	PlainSHA256    string `json:"plain_sha256"`
	KeyFingerprint string `json:"key_fingerprint"`
	AppVersion     string `json:"app_version"`
}

// BackupVerificationResult ist ein entschlüsseltes und geprüftes Backup. Die
// Datenbank darin liegt bis Close als Datei neben der laufenden.
type BackupVerificationResult struct {
	BackupFile     string
	Checksum       string
	KeyFingerprint string
	Details        string
	createdAt      time.Time
	dbFile         string
}

// Close löscht die entschlüsselte Kopie.
func (b *BackupVerificationResult) Close() {
	removeWorkDir(filepath.Dir(b.dbFile))
}

// realDatabasePath löst einen symbolischen Link auf, damit der Austausch die
// Datei selbst trifft und Zwischendateien auf demselben Dateisystem liegen.
func realDatabasePath() string {
	if resolved, err := filepath.EvalSymlinks(databaseFilePath()); err == nil {
		return resolved
	}
	return databaseFilePath()
}

// createWorkDir legt neben der Datenbank ein eigenes Verzeichnis für
// unverschlüsselte Zwischendateien an (Rechte 0700, eindeutiger Name).
func createWorkDir() (string, error) {
	path := realDatabasePath()
	return os.MkdirTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
}

func removeWorkDir(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("ERROR: Zwischendateien mit unverschlüsselten Daten bitte von Hand löschen: %v", err)
	}
}

// CreateEncryptedDatabaseBackup legt ein verschlüsseltes Backup in backups/ ab.
// Quelle ist ein mit VACUUM INTO erzeugter Schnappschuss: Eine Dateikopie der
// geöffneten Datenbank könnte alte und neue Seiten mischen.
func CreateEncryptedDatabaseBackup() (string, error) {
	// Bei einem Restore folgen mehrere Durchgänge aufeinander, der Speicher des
	// vorigen soll dann schon frei sein.
	defer debug.FreeOSMemory()

	if err := os.MkdirAll("backups", 0755); err != nil {
		return "", err
	}

	workDir, err := createWorkDir()
	if err != nil {
		return "", err
	}
	defer removeWorkDir(workDir)

	// Vor dem Schnappschuss genommen: Was danach geschieht, gilt beim Restore
	// als jünger als das Backup.
	createdAt := time.Now()
	snapshot := filepath.Join(workDir, "snapshot.db")
	if err := os.WriteFile(snapshot, nil, 0600); err != nil {
		return "", err
	}
	if _, err := DB.Exec(`VACUUM INTO ?`, snapshot); err != nil {
		return "", fmt.Errorf("Schnappschuss der Datenbank fehlgeschlagen: %w", err)
	}
	if err := verifySQLiteFileIntegrity(snapshot); err != nil {
		return "", err
	}

	buf, err := readForEncryption(snapshot)
	if err != nil {
		return "", err
	}
	manifest := BackupManifest{
		Version:     1,
		CreatedAt:   createdAt.UTC().Format(time.RFC3339),
		Algorithm:   "AES-256-GCM",
		PlainSHA256: sha256Hex(buf[securestore.NonceSize:]),
		AppVersion:  AppVersion(),
	}
	if manifest.KeyFingerprint, err = securestore.KeyFingerprint(); err != nil {
		return "", err
	}
	payload, err := securestore.EncryptInPlace(buf)
	if err != nil {
		return "", err
	}

	// CreateTemp vergibt einen freien Namen, auch bei zwei Backups in derselben
	// Sekunde. Unter der Endung .kgbak erscheint die Datei erst vollständig.
	file, err := os.CreateTemp("backups", "kleingarten_backup_"+createdAt.Format("2006-01-02_15-04-05")+"_*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	err = writeBackup(file, manifest, payload)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}

	backupPath := strings.TrimSuffix(file.Name(), ".tmp") + ".kgbak"
	if err := os.Rename(file.Name(), backupPath); err != nil {
		return "", err
	}
	return filepath.Base(backupPath), nil
}

// readForEncryption liest eine Datei mit Platz für Nonce und Prüfwert, damit
// sie beim Verschlüsseln nicht ein zweites Mal im Speicher liegt.
func readForEncryption(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	size := securestore.NonceSize + int(info.Size())
	buf := make([]byte, size, size+64)
	_, err = io.ReadFull(file, buf[securestore.NonceSize:])
	return buf, err
}

// writeBackup schreibt das Backup-Format, ein JSON-Objekt aus "manifest" und
// "ciphertext" (Base64). Der Chiffretext geht direkt in die Datei, statt als
// Text noch einmal im Speicher zu liegen.
func writeBackup(out io.Writer, manifest BackupManifest, payload []byte) error {
	head, err := json.MarshalIndent(manifest, "  ", "  ")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "{\n  \"manifest\": %s,\n  \"ciphertext\": \"", head)
	encoder := base64.NewEncoder(base64.StdEncoding, w)
	if _, err := encoder.Write(payload); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	w.WriteString("\"\n}")
	return w.Flush()
}

var errBackupFormat = errors.New("Die Datei ist kein Gartenamt-Backup oder wurde unvollständig übertragen.")

// readBackup ist das Gegenstück zu writeBackup. Alle Programmversionen
// schreiben das Manifest vor den Chiffretext. size ist die Dateigröße.
func readBackup(in io.Reader, size int64) (manifest BackupManifest, payload []byte, err error) {
	decoder := json.NewDecoder(in)
	expect := func(want json.Token) bool {
		token, err := decoder.Token()
		return err == nil && token == want
	}
	if !expect(json.Delim('{')) || !expect("manifest") || decoder.Decode(&manifest) != nil || !expect("ciphertext") {
		return manifest, nil, errBackupFormat
	}
	if manifest.Version > 1 {
		return manifest, nil, errors.New("Das Backup stammt aus einer neueren Programmversion. Bitte aktualisieren Sie zuerst die Anwendung.")
	}

	rest := bufio.NewReader(io.MultiReader(decoder.Buffered(), in))
	if separator, err := rest.ReadString('"'); err != nil || strings.TrimSpace(separator) != `: "` && strings.TrimSpace(separator) != `:"` {
		return manifest, nil, errBackupFormat
	}
	buf := bytes.NewBuffer(make([]byte, 0, max(0, size/4*3)+bytes.MinRead))
	if _, err := buf.ReadFrom(base64.NewDecoder(base64.StdEncoding, &untilQuote{in: rest})); err != nil {
		return manifest, nil, errBackupFormat
	}
	return manifest, buf.Bytes(), nil
}

// untilQuote liest bis zum schließenden Anführungszeichen. Endet die Datei
// vorher, ist sie abgeschnitten.
type untilQuote struct {
	in   *bufio.Reader
	done bool
}

func (u *untilQuote) Read(p []byte) (int, error) {
	if u.done {
		return 0, io.EOF
	}
	n, err := u.in.Read(p)
	if end := bytes.IndexByte(p[:n], '"'); end >= 0 {
		u.done = true
		return end, nil
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// VerifyEncryptedBackup entschlüsselt ein Backup und prüft, ob es sich mit
// dieser Programmversion wiederherstellen lässt. Die Fehlertexte sind für die
// Oberfläche bestimmt. Der Aufrufer muss das Ergebnis mit Close freigeben.
func VerifyEncryptedBackup(in io.Reader, size int64, name string) (*BackupVerificationResult, error) {
	defer debug.FreeOSMemory() // siehe CreateEncryptedDatabaseBackup
	manifest, payload, err := readBackup(in, size)
	if err != nil {
		return nil, err
	}

	fingerprint, err := securestore.KeyFingerprint()
	if err != nil {
		return nil, fmt.Errorf("Der Backup-Schlüssel ist nicht lesbar: %w", err)
	}
	plainData, err := securestore.DecryptBytes(payload)
	if err != nil && manifest.KeyFingerprint != fingerprint {
		return nil, fmt.Errorf("Das Backup wurde mit einem anderen Schlüssel verschlüsselt (Fingerprint des Backups: %s, "+
			"hinterlegter Schlüssel: %s). Es ist nicht defekt: Hinterlegen Sie den damaligen Schlüssel als APP_SECRET_KEY "+
			"oder die damalige Datei .app_secret und starten Sie die Anwendung neu.", manifest.KeyFingerprint, fingerprint)
	}
	if err != nil {
		return nil, errors.New("Das Backup ist beschädigt: Es passt zum hinterlegten Schlüssel, lässt sich aber nicht entschlüsseln.")
	}
	checksum := sha256Hex(plainData)
	if checksum != manifest.PlainSHA256 {
		return nil, errors.New("Das Backup ist beschädigt: Die Prüfsumme stimmt nicht.")
	}

	workDir, err := createWorkDir()
	if err != nil {
		return nil, fmt.Errorf("Die Zwischendatei neben der Datenbank konnte nicht angelegt werden: %w", err)
	}
	result := &BackupVerificationResult{
		BackupFile:     name,
		Checksum:       checksum,
		KeyFingerprint: manifest.KeyFingerprint,
		Details:        "Backup ist gültig und Datenbank-Integrität ist OK",
		dbFile:         filepath.Join(workDir, "restore.db"),
	}
	// Ohne lesbares Datum gilt alles als jünger (Nullwert).
	result.createdAt, _ = time.Parse(time.RFC3339, manifest.CreatedAt)

	if err := writeSynced(result.dbFile, plainData); err != nil {
		result.Close()
		return nil, fmt.Errorf("Die Zwischendatei neben der Datenbank konnte nicht geschrieben werden: %w", err)
	}
	if err := verifySQLiteFileIntegrity(result.dbFile); err != nil {
		result.Close()
		return nil, err
	}
	return result, nil
}

func writeSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// RestoreEncryptedDatabaseBackup ersetzt die laufende Datenbank durch ein
// geprüftes Backup und liefert den Namen der Sicherheitskopie des bisherigen
// Stands. Der Aufrufer muss sicherstellen, dass währenddessen niemand sonst auf
// DB zugreift (middleware.RunExclusive).
//
// Migration und Übernahme der Protokolle laufen vor dem Austausch in der
// Zwischendatei. Scheitert dabei etwas, wurde die laufende Datenbank gar nicht
// angefasst.
func RestoreEncryptedDatabaseBackup(b *BackupVerificationResult) (safetyBackup string, err error) {
	safetyBackup, err = CreateEncryptedDatabaseBackup()
	if err == nil {
		err = verifySafetyBackup(filepath.Join("backups", safetyBackup))
	}
	if err != nil {
		return "", fmt.Errorf("Die Sicherheitskopie der aktuellen Datenbank ist fehlgeschlagen, deshalb wurde nichts verändert (%w). "+
			"Ist die aktuelle Datenbank selbst beschädigt, beenden Sie die Anwendung, legen Sie die Datei %s beiseite, "+
			"starten Sie neu und spielen Sie das Backup dann ein.", err, filepath.Base(databaseFilePath()))
	}

	if err := prepareRestoredDatabase(b); err != nil {
		return safetyBackup, fmt.Errorf("Das Backup konnte nicht übernommen werden, die bisherige Datenbank ist unverändert: %w", err)
	}
	return safetyBackup, swapDatabase(b.dbFile)
}

// verifySafetyBackup liest die Sicherheitskopie zurück: Nach dem Austausch ist
// sie die einzige Spur des bisherigen Stands.
func verifySafetyBackup(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	result, err := VerifyEncryptedBackup(file, info.Size(), path)
	if err != nil {
		return err
	}
	result.Close()
	return nil
}

// prepareRestoredDatabase hebt die Datenbank aus dem Backup auf den aktuellen
// Schemastand und übernimmt die Protokolle der laufenden.
func prepareRestoredDatabase(b *BackupVerificationResult) error {
	restored, err := openDatabase(b.dbFile)
	if err != nil {
		return err
	}
	defer restored.Close()

	// applyPendingMigrations arbeitet auf DB.
	if err := func() error {
		current := DB
		defer func() { DB = current }()
		DB = restored
		return applyPendingMigrations()
	}(); err != nil {
		return err
	}
	if err := carryOverHistory(restored, b); err != nil {
		return fmt.Errorf("Protokolle konnten nicht übernommen werden: %w", err)
	}
	return restored.Close()
}

// carryOverHistory übernimmt Audit-Log und Restore-Historie, die jünger als das
// Backup sind, aus der laufenden Datenbank. Benutzer-IDs gelten in der anderen
// Datenbank nicht und entfallen, der Name bleibt. Was im Backup schon steht,
// wird nicht verdoppelt; die Minute Abstand deckt Backups ab, deren Zeitangabe
// erst nach dem Lesen der Datenbank entstand.
//
// Einträge zum Backup-Schlüssel und dessen Zähler kommen unabhängig vom Alter
// mit: Sie beschreiben den Schlüssel dieser Installation, nicht den Datenstand.
func carryOverHistory(restored *sql.DB, b *BackupVerificationResult) error {
	ctx := context.Background()
	conn, err := restored.Conn(ctx) // ATTACH gilt nur für eine Verbindung
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS live`, realDatabasePath()); err != nil {
		return err
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	since := b.createdAt.Add(-time.Minute).UTC().Format("2006-01-02 15:04:05")
	for _, step := range []struct {
		query string
		args  []interface{}
	}{
		{`INSERT INTO main.audit_log (user_id, username, action, description, table_name, record_id, old_values, new_values, ip_address, user_agent, timestamp)
			SELECT NULL, username, action, description, table_name, record_id, old_values, new_values, ip_address, user_agent, timestamp
			FROM live.audit_log a
			WHERE (COALESCE(julianday(a.timestamp) >= julianday(?), 1) OR a.action IN (?, ?))
			AND NOT EXISTS (SELECT 1 FROM main.audit_log m WHERE m.timestamp IS a.timestamp AND m.action = a.action
				AND m.username IS a.username AND m.description IS a.description)
			ORDER BY a.id`, []interface{}{since, auditKeyRevealed, auditKeyAcknowledged}},
		{`INSERT INTO main.restore_history (backup_file, backup_checksum, status, details, created_at)
			SELECT backup_file, backup_checksum, status, details, created_at
			FROM live.restore_history h
			WHERE COALESCE(julianday(h.created_at) >= julianday(?), 1)
			AND NOT EXISTS (SELECT 1 FROM main.restore_history m WHERE m.created_at IS h.created_at
				AND m.backup_file = h.backup_file AND m.status = h.status AND m.details IS h.details)
			ORDER BY h.id`, []interface{}{since}},
		{`DELETE FROM main.app_security_state`, nil},
		{`INSERT INTO main.app_security_state (id, key_reveal_count, key_acknowledged, key_last_reveal_at, updated_at, created_at)
			SELECT id, key_reveal_count, key_acknowledged, key_last_reveal_at, updated_at, created_at FROM live.app_security_state`, nil},
		{`INSERT INTO main.restore_history (backup_file, backup_checksum, status, details) VALUES (?, ?, 'success', ?)`,
			[]interface{}{b.BackupFile, b.Checksum, b.Details}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// swapDatabase setzt newFile an die Stelle der laufenden Datenbank. Bei jedem
// Fehler liegt danach wieder die bisherige Datei am Platz und ist geöffnet.
func swapDatabase(newFile string) error {
	path := realDatabasePath()
	const unchanged = "Der Austausch der Datenbank ist fehlgeschlagen, die bisherige Datenbank ist weiter in Betrieb: %w"

	if err := DB.Close(); err != nil {
		return reopenDatabase(path, fmt.Errorf(unchanged, err))
	}
	// Ein Journal der alten Datei würde SQLite auf die neue anwenden. Nach dem
	// Schließen gibt es nur dann eines, wenn noch jemand mit ihr arbeitet.
	for _, suffix := range sqliteSidecars {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			return reopenDatabase(path, fmt.Errorf(unchanged, fmt.Errorf("%s ist noch vorhanden, ein anderes Programm verwendet die Datenbank", filepath.Base(path)+suffix)))
		}
	}

	// Mit einem zweiten Namen für die alte Datei liegt zu jedem Zeitpunkt eine
	// vollständige Datenbank am Platz, auch bei einem Absturz. Manche
	// Dateisysteme (FAT, Netzlaufwerke) kennen das nicht, dann wird umbenannt.
	previous := filepath.Dir(newFile) + ".vorher"
	if err := os.Link(path, previous); err != nil {
		if err := os.Rename(path, previous); err != nil {
			return reopenDatabase(path, fmt.Errorf(unchanged, err))
		}
	}

	err := os.Rename(newFile, path)
	if err == nil {
		var restored *sql.DB
		if restored, err = openDatabase(path); err == nil {
			DB = restored
			// Der bisherige Stand liegt verschlüsselt in der Sicherheitskopie.
			if err := os.Remove(previous); err != nil {
				log.Printf("ERROR: Bisherige Datenbank (unverschlüsselt) bitte von Hand löschen: %v", err)
			}
			return nil
		}
		for _, suffix := range sqliteSidecars {
			_ = os.Remove(path + suffix) // gehört zur verworfenen neuen Datei
		}
	}

	if renameErr := os.Rename(previous, path); renameErr != nil {
		log.Printf("KRITISCH: Bisherige Datenbank konnte nicht zurückbenannt werden: %v", renameErr)
		return fmt.Errorf("Der Austausch der Datenbank ist fehlgeschlagen (%w). Die bisherige Datenbank liegt unter %s: "+
			"Bitte die Anwendung beenden, diese Datei in %s umbenennen und neu starten.", err, previous, filepath.Base(path))
	}
	_ = os.Remove(previous) // zweiter Name derselben Datei, falls Rename ihn stehen ließ
	return reopenDatabase(path, fmt.Errorf(unchanged, err))
}

// sqliteSidecars sind die Endungen der Dateien, die SQLite neben einer
// geöffneten Datenbank führt.
var sqliteSidecars = []string{"-journal", "-wal", "-shm"}

func openDatabase(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	// Ping öffnet nur die Datei, erst eine Abfrage liest sie.
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master`).Scan(&tables); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// reopenDatabase nimmt die bisherige Datenbank nach einem gescheiterten
// Austausch wieder in Betrieb und gibt cause zurück.
func reopenDatabase(path string, cause error) error {
	reopened, err := openDatabase(path)
	if err != nil {
		log.Printf("KRITISCH: Datenbank konnte nach fehlgeschlagenem Restore nicht wieder geöffnet werden: %v", err)
		return fmt.Errorf("Der Austausch der Datenbank ist fehlgeschlagen (%w). Bitte starten Sie die Anwendung neu.", errors.Join(errors.Unwrap(cause), err))
	}
	DB = reopened
	return cause
}

// RecordFailedRestore hält eine gescheiterte Wiederherstellung fest.
func RecordFailedRestore(fileName string, cause error) {
	if _, err := DB.Exec(`INSERT INTO restore_history (backup_file, backup_checksum, status, details) VALUES (?, '', 'failed', ?)`,
		fileName, cause.Error()); err != nil {
		log.Printf("ERROR: Restore-Historie: %v", err)
	}
}

// verifySQLiteFileIntegrity prüft eine Datenbankdatei auf Schäden und darauf,
// dass diese Programmversion ihr Schema kennt.
func verifySQLiteFileIntegrity(path string) error {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return err
	}
	defer db.Close()

	var result string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("Die Datenbank ist beschädigt: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("Die Datenbank ist beschädigt: %s", result)
	}

	// Backups aus der Zeit vor dem Migrationssystem haben diese Tabelle nicht.
	var version int
	err = db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	if err == nil && version > len(migrations) {
		return fmt.Errorf("Die Datenbank stammt aus einer neueren Programmversion (Schema %d, hier bekannt bis %d). "+
			"Bitte aktualisieren Sie zuerst die Anwendung.", version, len(migrations))
	}
	return nil
}

func sha256Hex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
