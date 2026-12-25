package models

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Stellt sich erst nach dem Umbenennen heraus, dass die neue Datei unbrauchbar
// ist, kommt die bisherige Datenbank zurück - und kein Journal der verworfenen
// Datei gerät an sie.
func TestAustauschMitUnbrauchbarerDateiWirdZurueckgenommen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	lesefehlerTestDB(t, path)
	t.Cleanup(func() { DB.Close() })
	lesefehlerExec(t, `INSERT INTO parzellen (nummer, groesse, verein) VALUES ('aktuell', 1, 'KGV')`)

	workDir, err := createWorkDir()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(workDir); err != nil || info.Mode().Perm() != 0700 || filepath.Dir(workDir) != filepath.Dir(realDatabasePath()) {
		t.Errorf("Arbeitsverzeichnis %s: %v", workDir, err)
	}
	neu := filepath.Join(workDir, "restore.db")
	if err := os.WriteFile(neu, []byte(strings.Repeat("keine Datenbank ", 100)), 0600); err != nil {
		t.Fatal(err)
	}

	if err := swapDatabase(neu); err == nil || !strings.Contains(err.Error(), "weiter in Betrieb") {
		t.Errorf("Meldung: %v", err)
	}
	removeWorkDir(workDir)
	var nummer string
	if err := DB.QueryRow(`SELECT nummer FROM parzellen`).Scan(&nummer); err != nil || nummer != "aktuell" {
		t.Errorf("bisherige Datenbank: %q, %v", nummer, err)
	}
	lesefehlerExec(t, `DELETE FROM parzellen`)
	if dateien, _ := filepath.Glob(filepath.Join(dir, "*")); len(dateien) != 1 {
		t.Errorf("Dateien nach dem Zurücknehmen: %v", dateien)
	}
}

// Ist die Datenbank über einen symbolischen Link eingebunden, wird die Datei
// ausgetauscht und nicht der Link.
func TestAustauschFolgtSymbolischemLink(t *testing.T) {
	daten, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	if err := os.Symlink(filepath.Join(daten, "echt.db"), "link.db"); err != nil {
		t.Skip(err)
	}
	lesefehlerTestDB(t, "link.db")
	t.Cleanup(func() { DB.Close() })

	name, err := CreateEncryptedDatabaseBackup()
	if err != nil {
		t.Fatal(err)
	}
	datei, err := os.Open(filepath.Join("backups", name))
	if err != nil {
		t.Fatal(err)
	}
	defer datei.Close()
	info, _ := datei.Stat()
	backup, err := VerifyEncryptedBackup(datei, info.Size(), name)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if _, err := RestoreEncryptedDatabaseBackup(backup); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat("link.db"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Link wurde ersetzt: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(daten, "echt.db")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("Zieldatei: %v", err)
	}
}
