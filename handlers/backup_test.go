package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/securestore"
	"github.com/bl0rb/gartenamt/services"
)

// backupDatei ist das Format, das alle bisherigen Versionen als ein JSON-Objekt
// schreiben und lesen.
type backupDatei struct {
	Manifest   models.BackupManifest `json:"manifest"`
	Ciphertext string                `json:"ciphertext"`
}

func backupGCM(t *testing.T, key []byte) cipher.AEAD {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return gcm
}

func backupSchluessel(t *testing.T) []byte {
	t.Helper()
	text, err := securestore.KeyBase64()
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// altesBackup verpackt eine Datenbankdatei so, wie es Version 1.3.0 tat.
func altesBackup(t *testing.T, dbFile string, key []byte, createdAt time.Time) []byte {
	t.Helper()
	plain, err := os.ReadFile(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	nonce := bytes.Repeat([]byte{7}, 12)
	pruefsumme, fingerprint := sha256.Sum256(plain), sha256.Sum256(key)
	content, err := json.MarshalIndent(backupDatei{
		Manifest: models.BackupManifest{Version: 1, CreatedAt: createdAt.UTC().Format(time.RFC3339), Algorithm: "AES-256-GCM",
			PlainSHA256: hex.EncodeToString(pruefsumme[:]), KeyFingerprint: hex.EncodeToString(fingerprint[:8]), AppVersion: "1.3.0"},
		Ciphertext: base64.StdEncoding.EncodeToString(backupGCM(t, key).Seal(nonce, nonce, plain, nil)),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// backupOeffnen entschlüsselt ein Backup unabhängig von der Anwendung.
func backupOeffnen(t *testing.T, name string) (*sql.DB, models.BackupManifest) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("backups", name))
	if err != nil {
		t.Fatal(err)
	}
	var datei backupDatei
	if err := json.Unmarshal(content, &datei); err != nil {
		t.Fatalf("Backup ist kein JSON-Objekt: %v", err)
	}
	payload, err := base64.StdEncoding.DecodeString(datei.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := backupGCM(t, backupSchluessel(t)).Open(nil, payload[:12], payload[12:], nil)
	if err != nil {
		t.Fatal(err)
	}
	return testDatenbank(t, plain), datei.Manifest
}

func testDatenbank(t *testing.T, content []byte) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inhalt.db")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// kopieAlsBackup kopiert den aktuellen Stand, ändert die Kopie und verpackt sie
// im bisherigen Format.
func kopieAlsBackup(t *testing.T, aenderungen ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kopie.db")
	sitzungExec(t, `VACUUM INTO ?`, path)
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range aenderungen {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	db.Close()
	return altesBackup(t, path, backupSchluessel(t), time.Now())
}

func (e *testEnv) backupUpload(t *testing.T, action, name string, content []byte, session *services.Session) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("action", action)
	part, err := form.CreateFormFile("backup_file", name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(content)
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/admin/backup", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: "session_id", Value: session.ID})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func zaehle(t *testing.T, db *sql.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func erstelleBackup(t *testing.T) (name string, content []byte) {
	t.Helper()
	name, err := models.CreateDatabaseBackup()
	if err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(filepath.Join("backups", name))
	if err != nil {
		t.Fatal(err)
	}
	return name, content
}

// dbAufraeumen schließt die nach einem Restore geöffnete Datenbank.
func dbAufraeumen(t *testing.T) { t.Cleanup(func() { models.DB.Close() }) }

// keineZwischendateien: Neben der Datenbank liegt nichts Unverschlüsseltes mehr.
func keineZwischendateien(t *testing.T) {
	t.Helper()
	dateien, _ := filepath.Glob("test.db?*")
	if len(dateien) > 0 {
		t.Errorf("Zwischendateien bleiben liegen: %v", dateien)
	}
}

const parzelleSQL = `INSERT INTO parzellen (nummer, groesse, verein) VALUES (?, 100, 'KGV')`

// Ein Backup darf nie einen halb geschriebenen Stand enthalten. Hier hat eine
// offene Transaktion bereits Seiten in die Datenbankdatei ausgelagert.
func TestBackupEnthaeltNurAbgeschlossenes(t *testing.T) {
	newTestEnv(t)
	sitzungExec(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
		INSERT INTO email_logs (recipient, subject, message, status) SELECT 'a', 'alt', hex(randomblob(500)), 'sent' FROM n`)

	ctx := context.Background()
	schreiber, err := models.DB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer schreiber.Close()
	// Die Verbindung, die das Backup bekommt, soll nicht lange auf die Sperre warten.
	sitzungExec(t, `PRAGMA busy_timeout = 1`)
	for _, query := range []string{`PRAGMA cache_size = 5`, `BEGIN`, `UPDATE email_logs SET subject = 'neu'`} {
		if _, err := schreiber.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}

	if name, err := models.CreateDatabaseBackup(); err == nil {
		db, _ := backupOeffnen(t, name)
		var ergebnis string
		if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ergebnis); err != nil || ergebnis != "ok" {
			t.Errorf("Backup ist beschädigt: %s, %v", ergebnis, err)
		}
		if n := zaehle(t, db, `SELECT COUNT(*) FROM email_logs WHERE subject = 'neu'`); n != 0 {
			t.Errorf("Backup enthält %d nie abgeschlossene Änderungen", n)
		}
	}

	if _, err := schreiber.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	name, _ := erstelleBackup(t)
	db, manifest := backupOeffnen(t, name)
	if n := zaehle(t, db, `SELECT COUNT(*) FROM email_logs WHERE subject = 'alt'`); n != 2000 {
		t.Errorf("Backup nach dem Rollback: %d Zeilen", n)
	}
	if manifest.AppVersion != readApplicationVersion() {
		t.Errorf("Version im Manifest = %q, Systeminfo zeigt %q", manifest.AppVersion, readApplicationVersion())
	}
	keineZwischendateien(t)
	if info, err := os.Stat(filepath.Join("backups", name)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("Rechte des Backups: %v, %v", info.Mode(), err)
	}
}

func TestBackupsUeberschreibenSichNicht(t *testing.T) {
	newTestEnv(t)
	namen := map[string]bool{}
	for range 3 {
		name, _ := erstelleBackup(t)
		namen[name] = true
	}
	if dateien := listFileNames("backups/*"); len(namen) != 3 || len(dateien) != 3 {
		t.Errorf("3 Backups ergeben die Dateien %v", dateien)
	}
}

// Backups aller Versionen müssen sich einspielen lassen, auch mit altem Schema.
func TestAltesBackupWirdWiederhergestellt(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, parzelleSQL, "ausBackup")
	content := kopieAlsBackup(t, `ALTER TABLE email_logs DROP COLUMN monat`, `ALTER TABLE email_logs DROP COLUMN jahr`,
		`DELETE FROM schema_migrations WHERE version >= 6`)
	sitzungExec(t, `DELETE FROM parzellen`)
	version := models.SchemaVersion()

	if rec := e.backupUpload(t, "database_verify", "alt.kgbak", content, e.session); rec.Code != http.StatusSeeOther {
		t.Errorf("Prüfung: %d %s", rec.Code, rec.Body)
	}
	if rec := e.backupUpload(t, "database_restore", "alt.kgbak", content, e.session); !zumLogin(rec) {
		t.Fatalf("Restore: %d %s", rec.Code, rec.Body)
	}
	dbAufraeumen(t)
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM parzellen WHERE nummer = 'ausBackup'`); n != 1 {
		t.Error("Datenstand des Backups fehlt")
	}
	if got := models.SchemaVersion(); got != version || version < 6 {
		t.Errorf("Schema-Version %d, erwartet %d", got, version)
	}
	keineZwischendateien(t)
}

// Der Pfad der Datenbank kommt aus DB_PATH und hat mit dem Arbeitsverzeichnis
// nichts zu tun. Zwischendateien gehören neben die Datenbank: Nur dort
// funktioniert das Umbenennen sicher.
func TestDatenbankAusserhalbDesArbeitsverzeichnisses(t *testing.T) {
	e := newTestEnv(t)
	ziel := filepath.Join(t.TempDir(), "verein.db")
	sitzungExec(t, `VACUUM INTO ?`, ziel)
	models.DB.Close()
	if _, err := models.InitDB(ziel); err != nil {
		t.Fatal(err)
	}
	dbAufraeumen(t)
	content := kopieAlsBackup(t, `INSERT INTO parzellen (nummer, groesse, verein) VALUES ('neu', 1, 'KGV')`)

	info, err := models.GetSystemInfo()
	if err != nil || info.DatabaseSize == 0 {
		t.Errorf("Datenbankgröße = %d, %v", info.DatabaseSize, err)
	}

	// Stünde hier noch etwas mit dem früheren festen Namen, dürfte es nicht stören.
	if err := os.Mkdir("kleingarten.restore.tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if rec := e.backupUpload(t, "database_restore", "b.kgbak", content, e.session); !zumLogin(rec) {
		t.Fatalf("Restore: %d %s", rec.Code, rec.Body)
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM parzellen WHERE nummer = 'neu'`); n != 1 {
		t.Error("Datenstand des Backups fehlt")
	}
	if dateien, _ := filepath.Glob(ziel + "?*"); len(dateien) > 0 {
		t.Errorf("neben der Datenbank bleibt liegen: %v", dateien)
	}
}

// Was seit dem Backup protokolliert wurde, muss den Restore überstehen.
func TestRestoreBehaeltJuengereProtokolle(t *testing.T) {
	e := newTestEnv(t)
	writeAudit(httptest.NewRequest(http.MethodGet, "/", nil), "VOR_DEM_BACKUP", "gemeinsam", nil, nil)
	_, content := erstelleBackup(t)

	_, vera := sitzungBenutzer(t, "vera", models.RoleVorstand)
	if rec := e.request(t, "/admin/bauindex", url.Values{"jahr": {"2031"}, "bauindex": {"50"}}, vera); rec.Code != http.StatusSeeOther {
		t.Fatalf("Bauindex: %d", rec.Code)
	}
	sitzungExec(t, `INSERT INTO restore_history (backup_file, status, details) VALUES ('frueher.kgbak', 'success', 'x')`)
	sitzungExec(t, `INSERT INTO restore_history (backup_file, status, created_at) VALUES ('uralt.kgbak', 'success', '2001-01-01 00:00:00')`)
	sitzungExec(t, `INSERT INTO app_security_state (id, key_reveal_count) VALUES (1, 2)`)

	if rec := e.backupUpload(t, "database_restore", "b.kgbak", content, e.session); !zumLogin(rec) {
		t.Fatalf("Restore: %d %s", rec.Code, rec.Body)
	}
	dbAufraeumen(t)

	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM bauindex_tabelle WHERE jahr = 2031`); n != 0 {
		t.Error("Datenstand wurde nicht zurückgesetzt")
	}
	eintraege := auditEintraege(t, "BAUINDEX_ANGELEGT")
	if len(eintraege) != 1 || eintraege[0].Benutzer != "vera" || eintraege[0].BenutzerID != nil {
		t.Errorf("Audit-Eintrag nach dem Backup: %+v", eintraege)
	}
	if n := len(auditEintraege(t, "VOR_DEM_BACKUP")); n != 1 {
		t.Errorf("Eintrag aus dem Backup steht %d-mal im Log", n)
	}
	for name, want := range map[string]int{"frueher.kgbak": 1, "b.kgbak": 1, "uralt.kgbak": 0} {
		if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM restore_history WHERE backup_file = ?`, name); n != want {
			t.Errorf("restore_history %s: %d Einträge, erwartet %d", name, n, want)
		}
	}
	// Der Schlüssel ist derselbe geblieben, also auch sein Anzeigezähler.
	if state, err := models.GetBackupKeyState(); err != nil || state.RevealCount != 2 {
		t.Errorf("Anzeigezähler nach dem Restore: %+v, %v", state, err)
	}
}

// Scheitert ein Restore, arbeitet die Anwendung mit den bisherigen Daten weiter
// und nennt den Grund.
func TestGescheiterterRestoreAendertNichts(t *testing.T) {
	for name, c := range map[string]struct {
		vorbereiten func(t *testing.T) (content []byte)
		meldung     string
	}{
		"Migration scheitert": {func(t *testing.T) []byte {
			return kopieAlsBackup(t, `DELETE FROM schema_migrations WHERE version >= 6`, `DROP TABLE email_logs`)
		}, "email_logs"},
		"Schema zu neu": {func(t *testing.T) []byte {
			return kopieAlsBackup(t, `INSERT INTO schema_migrations (version, name) VALUES (999, 'zukunft')`)
		}, "neueren Programmversion"},
		"Sicherheitskopie unmöglich": {func(t *testing.T) []byte {
			content := kopieAlsBackup(t)
			beschaedigeTabelle(t, "maengel")
			return content
		}, "Sicherheitskopie"},
		"Journal vorhanden": {func(t *testing.T) []byte {
			content := kopieAlsBackup(t)
			if err := os.WriteFile("test.db-shm", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return content
		}, "test.db-shm"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t)
			content := c.vorbereiten(t)
			dbAufraeumen(t)
			sitzungExec(t, parzelleSQL, "aktuell")

			rec := e.backupUpload(t, "database_restore", "b.kgbak", content, e.session)
			if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "nicht wiederhergestellt") || !strings.Contains(body, c.meldung) {
				t.Errorf("Status %d, Meldung ohne %q", rec.Code, c.meldung)
			}
			if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM parzellen WHERE nummer = 'aktuell'`); n != 1 {
				t.Error("bisheriger Datenstand ist verloren")
			}
			sitzungExec(t, parzelleSQL, "danach")
			if len(auditEintraege(t, "BACKUP_RESTORE_FEHLGESCHLAGEN")) != 1 {
				t.Error("Audit-Eintrag fehlt")
			}
			if rec := e.request(t, "/dashboard", nil, e.session); rec.Code != http.StatusOK {
				t.Errorf("Anwendung danach: %d", rec.Code)
			}
			os.Remove("test.db-shm")
			keineZwischendateien(t)
		})
	}
}

// beschaedigeTabelle überschreibt die Wurzelseite einer Tabelle in der Datei.
func beschaedigeTabelle(t *testing.T, tabelle string) {
	t.Helper()
	seite := zaehle(t, models.DB, `SELECT rootpage FROM sqlite_master WHERE name = ?`, tabelle)
	groesse := zaehle(t, models.DB, `PRAGMA page_size`)
	models.DB.Close()
	datei, err := os.OpenFile("test.db", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := datei.WriteAt(bytes.Repeat([]byte{0xAB}, groesse), int64((seite-1)*groesse)); err != nil {
		t.Fatal(err)
	}
	datei.Close()
	if _, err := models.InitDB("test.db"); err != nil {
		t.Fatal(err)
	}
}

// Eine Transaktion, die beim Restore noch offen ist, darf nicht in die
// ausgetauschte Datei schreiben: Ihr Ergebnis wäre verloren.
func TestRestoreVerliertKeineOffeneTransaktion(t *testing.T) {
	newTestEnv(t)
	_, content := erstelleBackup(t)
	tx, err := models.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(parzelleSQL, "bestätigt"); err != nil {
		t.Fatal(err)
	}

	backup, err := models.VerifyEncryptedBackup(bytes.NewReader(content), int64(len(content)), "b.kgbak")
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	// Direkt aufgerufen: Der Handler schriebe den Fehlschlag ins Audit-Log und
	// wartete dabei auf die offene Transaktion.
	if _, err := models.RestoreEncryptedDatabaseBackup(backup); err == nil || !strings.Contains(err.Error(), "weiter in Betrieb") {
		t.Errorf("Restore trotz offener Transaktion: %v", err)
	}
	dbAufraeumen(t)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM parzellen WHERE nummer = 'bestätigt'`); n != 1 {
		t.Error("abgeschlossene Transaktion ist verloren")
	}
}

// laufenderUpload schickt eine Anfrage, deren Körper erst mit fertig endet.
func (e *testEnv) laufenderUpload(t *testing.T) (fertig func(), antwort chan *httptest.ResponseRecorder) {
	t.Helper()
	lesen, schreiben := io.Pipe()
	form := multipart.NewWriter(schreiben)
	req := httptest.NewRequest(http.MethodPost, "/admin/backup", lesen)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: "session_id", Value: e.session.ID})
	antwort = make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		antwort <- rec
	}()
	// Kehrt zurück, sobald der Handler liest - die Anfrage läuft also.
	if err := form.WriteField("action", "database_backup"); err != nil {
		t.Fatal(err)
	}
	return func() { form.Close(); schreiben.Close() }, antwort
}

func TestRestoreWartetAufLaufendeAnfragen(t *testing.T) {
	e := newTestEnv(t)
	_, content := erstelleBackup(t)
	fertig, upload := e.laufenderUpload(t)

	restore := make(chan *httptest.ResponseRecorder, 1)
	go func() { restore <- e.backupUpload(t, "database_restore", "b.kgbak", content, e.session) }()

	// Neue Anfragen werden abgewiesen, solange der Restore wartet.
	for gesperrt := false; !gesperrt; {
		select {
		case rec := <-restore:
			dbAufraeumen(t)
			fertig()
			<-upload
			t.Fatalf("Restore (Status %d) hat die laufende Anfrage nicht abgewartet", rec.Code)
		default:
			gesperrt = e.request(t, "/parzellen", nil, e.session).Code == http.StatusServiceUnavailable
		}
	}
	seite := e.request(t, "/parzellen", nil, e.session)
	assertVollstaendigeSeite(t, seite, http.StatusServiceUnavailable)
	if !strings.Contains(seite.Body.String(), "wiederhergestellt") || seite.Header().Get("Retry-After") == "" {
		t.Error("Wartungshinweis fehlt")
	}
	if rec := e.request(t, "/static/app.js", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("statische Datei während der Sperre: %d", rec.Code)
	}

	fertig()
	if rec := <-upload; rec.Code != http.StatusOK {
		t.Errorf("laufende Anfrage: Status %d", rec.Code)
	}
	if rec := <-restore; !zumLogin(rec) {
		t.Errorf("Restore: Status %d %s", rec.Code, rec.Body)
	}
	dbAufraeumen(t)
	if rec := e.request(t, "/login", nil, nil); rec.Code != http.StatusOK {
		t.Errorf("nach dem Restore: Status %d", rec.Code)
	}
}

// Eine Anfrage, die nicht fertig wird, darf die Anwendung nicht sperren.
func TestRestoreGibtNachWartezeitAuf(t *testing.T) {
	e := newTestEnv(t)
	vorher := restoreWartezeit
	restoreWartezeit = time.Millisecond
	t.Cleanup(func() { restoreWartezeit = vorher })
	_, content := erstelleBackup(t)
	sitzungExec(t, parzelleSQL, "aktuell")
	fertig, upload := e.laufenderUpload(t)

	rec := e.backupUpload(t, "database_restore", "b.kgbak", content, e.session)
	if !strings.Contains(rec.Body.String(), "noch nicht abgeschlossen") {
		t.Errorf("Status %d ohne Begründung", rec.Code)
	}
	if rec := e.request(t, "/parzellen", nil, e.session); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "aktuell") {
		t.Errorf("Anwendung bleibt gesperrt: %d", rec.Code)
	}
	fertig()
	<-upload
	keineZwischendateien(t)
}

// Zwei Restores und normale Zugriffe gleichzeitig: Jede Anfrage bekommt eine
// gültige Antwort, am Ende steht der Stand des Backups (auch für den Race-Detektor).
func TestGleichzeitigeRestores(t *testing.T) {
	e := newTestEnv(t)
	_, content := erstelleBackup(t)
	sitzungExec(t, parzelleSQL, "danach")

	restores := make(chan *httptest.ResponseRecorder, 2)
	for i := range 2 {
		go func() {
			restores <- e.backupUpload(t, "database_restore", fmt.Sprintf("b%d.kgbak", i), content, e.session)
		}()
	}
	erfolge := 0
	for offen := 2; offen > 0; {
		select {
		case rec := <-restores:
			offen--
			// Der Unterlegene wird abgewiesen oder ist bereits abgemeldet.
			if rec.Header().Get("Location") == "/login?message=restore" {
				erfolge++
			}
		default:
			if rec := e.request(t, "/login", nil, nil); rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
				t.Errorf("gleichzeitige Anfrage: Status %d", rec.Code)
			}
			if rec := e.request(t, "/dashboard", nil, e.session); rec.Code >= 500 && rec.Code != http.StatusServiceUnavailable {
				t.Errorf("gleichzeitige Anfrage mit Sitzung: Status %d", rec.Code)
			}
		}
	}
	dbAufraeumen(t)
	if erfolge == 0 {
		t.Error("kein Restore war erfolgreich")
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM parzellen`); n != 0 {
		t.Errorf("Datenstand ist nicht der des Backups: %d Parzellen", n)
	}
	keineZwischendateien(t)
}

// Ein falscher Schlüssel ist kein defektes Backup. Die Oberfläche muss die
// Fälle unterscheiden, der Fehlschlag steht im Audit-Log.
func TestBackupPruefungNenntUrsache(t *testing.T) {
	e := newTestEnv(t)
	_, gueltig := erstelleBackup(t)
	kopie := filepath.Join(t.TempDir(), "kopie.db")
	sitzungExec(t, `VACUUM INTO ?`, kopie)
	fremd := altesBackup(t, kopie, bytes.Repeat([]byte{1}, 32), time.Now())
	var datei backupDatei
	if err := json.Unmarshal(fremd, &datei); err != nil {
		t.Fatal(err)
	}
	mitte := len(gueltig) / 2
	ersatz := byte('A')
	if gueltig[mitte] == 'A' {
		ersatz = 'B'
	}

	for name, c := range map[string]struct {
		datei   string
		content []byte
		meldung []string
	}{
		"fremder Schlüssel": {"b.kgbak", fremd, []string{"anderen Schlüssel", "APP_SECRET_KEY", datei.Manifest.KeyFingerprint}},
		"beschädigt":        {"b.kgbak", append(append(bytes.Clone(gueltig[:mitte]), ersatz), gueltig[mitte+1:]...), []string{"beschädigt"}},
		"abgeschnitten":     {"b.kgbak", gueltig[:mitte], []string{"unvollständig"}},
		"kein Backup":       {"b.kgbak", []byte("PK\x03\x04"), []string{"kein Gartenamt-Backup"}},
		"falsche Endung":    {"b.zip", gueltig, []string{".kgbak"}},
		"zu neu":            {"b.kgbak", kopieAlsBackup(t, `INSERT INTO schema_migrations (version, name) VALUES (999, 'x')`), []string{"neueren Programmversion"}},
	} {
		for _, action := range []string{"database_verify", "database_restore"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				rec := e.backupUpload(t, action, c.datei, c.content, e.session)
				assertVollstaendigeSeite(t, rec, http.StatusOK)
				for _, text := range c.meldung {
					if !strings.Contains(rec.Body.String(), text) {
						t.Errorf("Meldung ohne %q", text)
					}
				}
			})
		}
	}
	if n := len(auditEintraege(t, "BACKUP_PRUEFUNG_FEHLGESCHLAGEN")); n != 6 {
		t.Errorf("%d Audit-Einträge für 6 gescheiterte Prüfungen", n)
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM restore_history WHERE status = 'failed'`); n != 6 {
		t.Errorf("%d Einträge in restore_history für 6 gescheiterte Restores", n)
	}
	keineZwischendateien(t)
}

// Große Uploads lagert Go in Zwischendateien aus, die niemand sonst aufräumt.
func TestUploadHinterlaesstKeineZwischendatei(t *testing.T) {
	e := newTestEnv(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	e.backupUpload(t, "database_verify", "gross.kgbak", make([]byte, 33<<20), e.session)
	if reste, _ := filepath.Glob(filepath.Join(tmp, "*")); len(reste) > 0 {
		t.Errorf("Upload bleibt liegen: %v", reste)
	}
}

func TestKomplettexportEnthaeltAlleTabellen(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, parzelleSQL, "A1")
	rec := e.request(t, "/admin/backup", url.Values{"action": {"csv_export_all"}}, e.session)
	archiv, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("Status %d, Content-Type %q: %v", rec.Code, rec.Header().Get("Content-Type"), err)
	}
	var namen []string
	for _, datei := range archiv.File {
		namen = append(namen, datei.Name)
		in, err := datei.Open()
		if err != nil {
			t.Fatal(err)
		}
		inhalt, err := io.ReadAll(in)
		if err != nil || !bytes.HasPrefix(inhalt, []byte("\uFEFF")) || bytes.Count(inhalt, []byte("\n")) == 0 {
			t.Errorf("%s: %q, %v", datei.Name, inhalt, err)
		}
		if datei.Name == "parzellen.csv" && !strings.Contains(string(inhalt), "A1") {
			t.Error("Parzelle fehlt im Export")
		}
	}
	if got := strings.Join(namen, " "); got != "parzellen.csv wertermittlungen.csv obstarten.csv zieranpflanzungen.csv bauindex.csv" {
		t.Errorf("Archiv enthält %q", got)
	}
}

// Exporte enthalten Pächterdaten im Klartext.
func TestExporteSindGeschuetztUndLoeschbar(t *testing.T) {
	e := newTestEnv(t)
	if err := os.Mkdir("exports", 0o755); err != nil { // aus einer früheren Version
		t.Fatal(err)
	}
	for _, form := range []url.Values{{"action": {"csv_export_all"}}, {"action": {"csv_export_single"}, "table": {"parzellen"}}} {
		e.request(t, "/admin/backup", form, e.session)
	}
	if info, _ := os.Stat("exports"); info.Mode().Perm() != 0o700 {
		t.Errorf("Rechte des Verzeichnisses: %v", info.Mode())
	}
	dateien := append(listFileNames("exports/*.zip"), listFileNames("exports/*.csv")...)
	if len(dateien) != 2 {
		t.Fatalf("Exporte: %v", dateien)
	}
	_, vorstand := sitzungBenutzer(t, "vera", models.RoleVorstand)
	_, kasse := sitzungBenutzer(t, "kasse", models.RoleKassenwart)
	for _, name := range dateien {
		if info, _ := os.Stat(filepath.Join("exports", name)); info.Mode().Perm() != 0o600 {
			t.Errorf("Rechte von %s: %v", name, info.Mode())
		}
		pfad := "/admin/exports/" + name
		if seite := e.request(t, "/admin/backup", nil, e.session).Body.String(); !strings.Contains(seite, `action="`+pfad+`/delete"`) {
			t.Errorf("Löschknopf für %s fehlt", name)
		}
		if rec := e.request(t, pfad, nil, e.session); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("Download %s: %d", name, rec.Code)
		}
		if rec := e.request(t, pfad+"/delete", url.Values{}, kasse); rec.Code != http.StatusForbidden {
			t.Errorf("Kassenwart: Status %d", rec.Code)
		}
		if rec := e.request(t, pfad+"/delete", nil, vorstand); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET: Status %d", rec.Code)
		}
		if _, err := os.Stat(filepath.Join("exports", name)); err != nil {
			t.Fatal("Datei ohne Berechtigung gelöscht")
		}
		if rec := e.request(t, pfad+"/delete", url.Values{}, vorstand); rec.Code != http.StatusSeeOther {
			t.Errorf("Löschen: Status %d", rec.Code)
		}
		if _, err := os.Stat(filepath.Join("exports", name)); !os.IsNotExist(err) {
			t.Errorf("%s ist noch da", name)
		}
	}
	if eintraege := auditEintraege(t, "EXPORT_GELOESCHT"); len(eintraege) != 2 || eintraege[0].Benutzer != "vera" {
		t.Errorf("Audit-Einträge: %+v", eintraege)
	}

	// Nur eigene Exportdateien, nichts außerhalb und keine Verweise.
	if err := os.Symlink(filepath.Join("..", "test.db"), "exports/verweis.csv"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("exports/notiz.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"..%2Ftest.db", "%2e%2e%5ctest.csv", "notiz.txt", "a.b.csv", ".csv", "verweis.csv", "fehlt.csv"} {
		if rec := e.request(t, "/admin/exports/"+name+"/delete", url.Values{}, e.session); rec.Code < 300 || rec.Code == http.StatusSeeOther {
			t.Errorf("%s: Status %d", name, rec.Code)
		}
	}
	for _, name := range []string{"test.db", "exports/notiz.txt", "exports/verweis.csv"} {
		if _, err := os.Lstat(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
