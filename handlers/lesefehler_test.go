package handlers

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

// lesefehlerServer stellt die echten Handler mit den echten Templates auf
// einer frischen SQLite-Datei bereit, angemeldet als Admin.
func lesefehlerServer(t *testing.T) http.Handler {
	t.Helper()
	quellbaum, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	vorher := GetEmbeddedFS()
	SetEmbeddedFS(os.DirFS(quellbaum))
	t.Cleanup(func() { SetEmbeddedFS(vorher) })

	dir := t.TempDir()
	t.Chdir(dir)
	db, err := models.InitDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	lesefehlerExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, email, telefon, notizen, paechter_strasse, paechter_hausnr, paechter_plz, paechter_ort, paechter_adress)
		VALUES (1, 'A1', 100, 'KGV', 'Muster', '', '', '', '', '', '', '', '')`)

	router := mux.NewRouter()
	router.HandleFunc("/dashboard", AdminDashboardHandler)
	router.HandleFunc("/admin/system-info", AdminSystemInfoHandler)
	router.HandleFunc("/admin/backup", AdminBackupHandler)
	router.HandleFunc("/admin/obstarten", AdminObstartenHandler)
	router.HandleFunc("/admin/zieranpflanzungen", AdminZieranpflanzungenHandler)
	router.HandleFunc("/admin/organization-settings", OrganizationSettingsHandler)
	router.HandleFunc("/parzellen/{id}", ParzelleDetailHandler)
	router.HandleFunc("/parzellen/{id}/edit", ParzelleEditHandler)
	router.HandleFunc("/parzellen/{parzelle_id}/invoice/pdf", InvoicePDFDownloadHandler)
	router.HandleFunc("/inspektion/{parzelle_id}", InspektionHandler)
	router.HandleFunc("/wertermittlung/{parzelle_id}", WertermittlungHandler)
	router.HandleFunc("/protokolle/inspektionen/{id}/delete", AdminInspektionLoeschenHandler)

	session := &services.Session{UserID: 1, Username: "admin", Role: "admin"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), middleware.SessionContextKey, session)))
	})
}

func lesefehlerExec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	if _, err := models.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func lesefehlerZaehlen(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := models.DB.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func lesefehlerGet(server http.Handler, pfad string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	server.ServeHTTP(w, httptest.NewRequest("GET", pfad, nil))
	return w
}

func lesefehlerPost(server http.Handler, pfad string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", pfad, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	server.ServeHTTP(w, r)
	return w
}

func lesefehlerImport(t *testing.T, server http.Handler, table, content string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("action", "csv_import")
	form.WriteField("table", table)
	part, err := form.CreateFormFile("csv_file", table+".csv")
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte(content))
	form.Close()

	r := httptest.NewRequest("POST", "/admin/backup", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	server.ServeHTTP(w, r)
	return w
}

// Fehlerhafte Zeilen müssen mit Anzahl und Text auf der Seite stehen; ein
// solcher Import darf nicht als "erfolgreich" gemeldet werden.
func TestCSVImportZeigtZeilenfehler(t *testing.T) {
	server := lesefehlerServer(t)
	w := lesefehlerImport(t, server, "bauindex", "Jahr;Bauindex\n2030;44,9\n2031;<b>\n2032;0\n")
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("Status %d: %s", w.Code, body)
	}
	for _, want := range []string{"1 von 3 Zeilen", "2 Zeilen", "Zeile 3", "Zeile 4", "Spalte Bauindex", "&lt;b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("Meldung %q fehlt auf der Seite", want)
		}
	}
	if strings.Contains(body, "Import erfolgreich") {
		t.Error("Import mit Zeilenfehlern als erfolgreich gemeldet")
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM bauindex_tabelle WHERE jahr >= 2030`); n != 1 {
		t.Errorf("%d Zeilen übernommen, erwartet 1", n)
	}

	w = lesefehlerImport(t, server, "bauindex", "Jahr;Bauindex\n2031;45\n")
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "success=import") {
		t.Errorf("fehlerfreier Import: Status %d, Location %q", w.Code, w.Header().Get("Location"))
	}
}

// Die auf der Backup-Seite angebotenen Beispieldateien müssen importierbar sein.
func TestCSVBeispieldateienSindImportierbar(t *testing.T) {
	server := lesefehlerServer(t)
	seite := lesefehlerGet(server, "/admin/backup").Body.String()

	for _, table := range []string{"parzellen", "obstarten"} {
		block := regexp.MustCompile(`(?s)case '` + table + `':(.*?)break;`).FindStringSubmatch(seite)
		if block == nil {
			t.Fatalf("Beispiel für %s nicht gefunden", table)
		}
		content := "\uFEFF"
		for _, zeile := range regexp.MustCompile(`content \+?= '(.*?)';`).FindAllStringSubmatch(block[1], -1) {
			content += strings.ReplaceAll(zeile[1], `\n`, "\n")
		}
		if w := lesefehlerImport(t, server, table, content); w.Code != http.StatusSeeOther {
			t.Errorf("Beispiel %s: Status %d, %s", table, w.Code, w.Body.String())
		}
	}
	// Das Beispiel darf keine vorhandene Parzelle überschreiben.
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM parzellen WHERE id = 1 AND nummer = 'A1'`); n != 1 {
		t.Error("Beispieldatei hat eine vorhandene Parzelle überschrieben")
	}
}

// Ein Datenbankfehler darf nicht wie "nichts zu tun" aussehen.
func TestDatenbankfehlerStattLeererAnzeige(t *testing.T) {
	for _, pfad := range []string{"/dashboard", "/admin/system-info", "/admin/organization-settings", "/parzellen/1", "/parzellen/1/edit", "/inspektion/1", "/wertermittlung/1"} {
		t.Run(pfad, func(t *testing.T) {
			server := lesefehlerServer(t)
			if w := lesefehlerGet(server, pfad); w.Code != http.StatusOK {
				t.Fatalf("Status %d ohne Fehler: %s", w.Code, w.Body.String())
			}
			models.DB.Close()
			if w := lesefehlerGet(server, pfad); w.Code != http.StatusInternalServerError {
				t.Errorf("Status %d bei geschlossener Datenbank, erwartet 500", w.Code)
			}
		})
	}
}

func TestUnbekannteParzelleBleibt404(t *testing.T) {
	server := lesefehlerServer(t)
	for _, pfad := range []string{"/parzellen/99", "/parzellen/99/edit", "/inspektion/99", "/wertermittlung/99"} {
		if w := lesefehlerGet(server, pfad); w.Code != http.StatusNotFound {
			t.Errorf("%s: Status %d, erwartet 404", pfad, w.Code)
		}
	}
}

// Unlesbare Protokolle dürfen nicht als "noch keine Inspektion" erscheinen.
func TestDefekteProtokolleSindKeinLeererStand(t *testing.T) {
	server := lesefehlerServer(t)
	lesefehlerExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum, maengel) VALUES (1, 1, 'unlesbar', '[kaputt')`)
	for _, pfad := range []string{"/parzellen/1", "/inspektion/1"} {
		if w := lesefehlerGet(server, pfad); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: Status %d, erwartet 500", pfad, w.Code)
		}
	}
	lesefehlerExec(t, `DELETE FROM inspektionen`)

	lesefehlerExec(t, `INSERT INTO wertermittlungen (id, parzelle_id, datum, laube_wert, details) VALUES (1, 1, '2024-01-01', 'kaputt', '{}')`)
	for _, pfad := range []string{"/parzellen/1", "/wertermittlung/1"} {
		if w := lesefehlerGet(server, pfad); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: Status %d, erwartet 500", pfad, w.Code)
		}
	}
	lesefehlerPost(server, "/wertermittlung/1", url.Values{"wasser_vorhanden": {"true"}})
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wertermittlungen`); n != 1 {
		t.Errorf("%d Wertermittlungen, unlesbarer Bestand führte zu einem Duplikat", n)
	}
}

// Fehlt nur das Anlagedatum, bleiben Akte und Dashboard benutzbar.
func TestFehlendesAnlagedatumBlockiertNicht(t *testing.T) {
	server := lesefehlerServer(t)
	lesefehlerExec(t, `UPDATE parzellen SET erstellt_am = NULL`)
	for _, pfad := range []string{"/parzellen/1", "/parzellen/1/edit", "/dashboard"} {
		w := lesefehlerGet(server, pfad)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "01.01.0001") {
			t.Errorf("%s: Status %d oder leeres Datum angezeigt", pfad, w.Code)
		}
	}
}

func TestDashboardZeigtLetzteAktivitaeten(t *testing.T) {
	server := lesefehlerServer(t)
	if body := lesefehlerGet(server, "/dashboard").Body.String(); !strings.Contains(body, "Parzelle angelegt") {
		t.Error("angelegte Parzelle fehlt unter den letzten Aktivitäten")
	}
}

func TestWertermittlungLehntUnendlicheWerteAb(t *testing.T) {
	server := lesefehlerServer(t)
	w := lesefehlerPost(server, "/wertermittlung/1", url.Values{"wege_flaeche": {"1e999"}, "wege_qualitaet": {"5"}})
	if w.Code == http.StatusSeeOther || !strings.Contains(w.Body.String(), "konnte nicht gespeichert werden") {
		t.Errorf("Status %d, Fehlermeldung fehlt", w.Code)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wertermittlungen`); n != 0 {
		t.Errorf("%d Wertermittlungen gespeichert", n)
	}

	w = lesefehlerPost(server, "/wertermittlung/1", url.Values{"wege_flaeche": {"10"}, "wege_qualitaet": {"5"}})
	if w.Code != http.StatusSeeOther || lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wertermittlungen WHERE gesamt_wert = 50`) != 1 {
		t.Errorf("gültige Wertermittlung nicht gespeichert (Status %d)", w.Code)
	}
}

func TestRechnungPDFBrichtBeiLesefehlerAb(t *testing.T) {
	server := lesefehlerServer(t)
	lesefehlerExec(t, `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten, noten) VALUES (1, 1, 2024, 1, 10, '')`)
	lesefehlerExec(t, `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten, noten) VALUES (1, 1, 2024, 1, 'kaputt', '')`)
	if w := lesefehlerGet(server, "/parzellen/1/invoice/pdf?month=1&year=2024&type=both"); w.Code != http.StatusInternalServerError {
		t.Errorf("Status %d, erwartet 500 statt einer Teilrechnung", w.Code)
	}
}

// Sind die abhängigen Wertermittlungen nicht lesbar, darf die Inspektion nicht
// gelöscht werden, als gäbe es keine.
func TestInspektionLoeschenBrichtBeiLesefehlerAb(t *testing.T) {
	server := lesefehlerServer(t)
	lesefehlerExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum, maengel) VALUES (1, 1, '2024-01-01', '[]')`)
	lesefehlerExec(t, `INSERT INTO wertermittlungen (parzelle_id, inspektion_id, datum, laube_wert, details) VALUES (1, 1, '2024-01-01', 'kaputt', '{}')`)
	w := lesefehlerPost(server, "/protokolle/inspektionen/1/delete", url.Values{"bestaetigung": {"LOESCHEN"}})
	if w.Code != http.StatusInternalServerError || lesefehlerZaehlen(t, `SELECT COUNT(*) FROM inspektionen`) != 1 {
		t.Errorf("Status %d, Inspektion trotz Lesefehler gelöscht", w.Code)
	}
}

func TestStammdatenformulareLehnenUngueltigePreiseAb(t *testing.T) {
	server := lesefehlerServer(t)
	for _, preis := range []string{"", "abc", "-1", "NaN"} {
		obst := url.Values{"name": {"Quitte"}, "kategorie": {"E1"}, "einheit": {"Stück"}, "standardpreis": {preis}, "max_anzahl": {"5"}}
		if w := lesefehlerPost(server, "/admin/obstarten", obst); w.Code == http.StatusSeeOther {
			t.Errorf("Obstpreis %q angenommen", preis)
		}
		zier := url.Values{"name": {"Moos"}, "kategorie": {"F1"}, "preis_pro_qm": {preis}}
		if w := lesefehlerPost(server, "/admin/zieranpflanzungen", zier); w.Code == http.StatusSeeOther {
			t.Errorf("Zierpreis %q angenommen", preis)
		}
	}
	if n := lesefehlerZaehlen(t, `SELECT (SELECT COUNT(*) FROM obstarten WHERE name = 'Quitte') + (SELECT COUNT(*) FROM zieranpflanzungen WHERE name = 'Moos')`); n != 0 {
		t.Errorf("%d Datensätze trotz ungültigem Preis gespeichert", n)
	}

	obst := url.Values{"name": {"Quitte"}, "kategorie": {"E1"}, "einheit": {"Stück"}, "standardpreis": {"27,50"}, "max_anzahl": {"5"}}
	if w := lesefehlerPost(server, "/admin/obstarten", obst); w.Code != http.StatusSeeOther {
		t.Errorf("gültiger Preis abgelehnt: %d %s", w.Code, w.Body.String())
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM obstarten WHERE name = 'Quitte' AND standardpreis = 27.5`); n != 1 {
		t.Error("Preis mit Komma nicht übernommen")
	}
}
