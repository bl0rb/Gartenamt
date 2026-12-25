package services

import (
	"bytes"
	"database/sql"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bl0rb/gartenamt/models"
)

// csvTestDB öffnet eine frische SQLite-Datei und wechselt in ein temporäres
// Arbeitsverzeichnis, damit Exporte nicht im Quellbaum landen.
func csvTestDB(t *testing.T) *CSVService {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	csvTestDBOeffnen(t, filepath.Join(dir, "test.db"))
	return NewCSVService()
}

func csvTestDBOeffnen(t *testing.T, path string) {
	t.Helper()
	db, err := models.InitDB(path)
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
}

func csvTestExec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	if _, err := models.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func csvTestZaehlen(t *testing.T, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := models.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// csvTestImport schickt den Inhalt durch einen echten Multipart-Upload.
func csvTestImport(t *testing.T, s *CSVService, table, content string) (*CSVImportReport, error) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("csv_file", table+".csv")
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte(content))
	form.Close()

	r := httptest.NewRequest("POST", "/admin/backup", &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	_, fileHeader, err := r.FormFile("csv_file")
	if err != nil {
		t.Fatal(err)
	}
	return s.ImportFromFile(fileHeader, table)
}

func csvTestMussImportieren(t *testing.T, s *CSVService, table, content string) *CSVImportReport {
	t.Helper()
	report, err := csvTestImport(t, s, table, content)
	if err != nil {
		t.Fatalf("Import %s: %v", table, err)
	}
	return report
}

const (
	alterParzellenKopf = "ID;Nummer;Groesse;Verein;Paechter_Name;Email;Telefon;Notizen;Kuendigung_Datum;Erstellt_Am\n"
	obstartenKopf      = "ID;Name;Kategorie;Einheit;Standardpreis;Max_Anzahl;Beschreibung;Aktiv\n"
	zierKopf           = "ID;Name;Kategorie;Preis_Pro_QM;Beschreibung;Max_Flaeche;Aktiv\n"
	bauindexKopf       = "Jahr;Bauindex\n"
)

// Der Import einer vorhandenen Parzelle darf weder die daran hängenden
// Protokolle und Abrechnungsdaten noch Spalten löschen, die in der Datei gar
// nicht vorkommen.
func TestImportParzellenBehaeltAbhaengigeDaten(t *testing.T) {
	s := csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, email, telefon, notizen, paechter_strasse, paechter_hausnr, paechter_plz, paechter_ort, paechter_adress, erstellt_am)
		VALUES (7, 'A7', 300, 'KGV', 'Muster', '', 'alt', '', 'Gartenweg', '3', '22111', 'Hamburg', 'Gartenweg 3, 22111 Hamburg', '2020-05-01 08:00:00')`)
	csvTestExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum, maengel) VALUES (1, 7, '2024-01-01', '[]')`)
	csvTestExec(t, `INSERT INTO wertermittlungen (parzelle_id, inspektion_id, datum, details) VALUES (7, 1, '2024-01-01', '{}')`)
	csvTestExec(t, `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (7, 1, 2024, 1, 2)`)
	csvTestExec(t, `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (7, 1, 2024, 1, 2)`)
	csvTestExec(t, `INSERT INTO email_logs (parzelle_id, recipient, subject, status) VALUES (7, 'a@b.de', 'x', 'sent')`)

	report := csvTestMussImportieren(t, s, "parzellen", alterParzellenKopf+"7;A7;310.5;KGV;Muster;;neu;;;\n")
	if report.ImportedRows != 1 || report.ErrorRows != 0 {
		t.Fatalf("Bericht = %+v", report)
	}

	for _, table := range []string{"inspektionen", "wertermittlungen", "wasser", "strom", "email_logs"} {
		if n := csvTestZaehlen(t, "SELECT COUNT(*) FROM "+table+" WHERE parzelle_id = 7"); n != 1 {
			t.Errorf("%s: %d Datensätze nach dem Import, erwartet 1", table, n)
		}
	}

	p, err := models.GetParzelleByID(7)
	if err != nil {
		t.Fatalf("Parzelle nach dem Import nicht lesbar: %v", err)
	}
	if p.Telefon != "neu" || p.Groesse != 310.5 {
		t.Errorf("Werte nicht übernommen: %+v", p)
	}
	if p.PaechterStrasse != "Gartenweg" || p.PaechterAdress != "Gartenweg 3, 22111 Hamburg" {
		t.Errorf("Adresse verloren: %+v", p)
	}
	if got := p.ErstelltAm.Format("2006-01-02 15:04:05"); got != "2020-05-01 08:00:00" {
		t.Errorf("Anlagedatum verändert: %s", got)
	}
}

// Trifft eine Zeile die eindeutige Nummer bzw. den eindeutigen Namen eines
// Datensatzes mit anderer ID, bleibt der Bestand unverändert.
func TestImportKonfliktMitAndererID(t *testing.T) {
	s := csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name) VALUES (1, 'A1', 100, 'KGV', 'Eins'), (2, 'A2', 200, 'KGV', 'Zwei')`)

	// Neue ID mit vergebener Nummer, vorhandene ID mit fremder Nummer, leere
	// ID mit vergebener Nummer - und dazwischen eine gültige Zeile.
	report := csvTestMussImportieren(t, s, "parzellen", alterParzellenKopf+
		"9;A1;1;X;X;;;;;\n"+
		"2;A1;1;X;X;;;;;\n"+
		";A2;1;X;X;;;;;\n"+
		"3;A3;300;KGV;Drei;;;;;\n")
	if report.ImportedRows != 1 || report.ErrorRows != 3 {
		t.Fatalf("Bericht = %+v", report)
	}
	for i, zeile := range []string{"Zeile 2", "Zeile 3", "Zeile 4"} {
		if !strings.Contains(report.Errors[i], zeile) || !strings.Contains(report.Errors[i], "Nummer") {
			t.Errorf("Meldung %d ohne Zeile/Spalte: %q", i, report.Errors[i])
		}
	}
	if n := csvTestZaehlen(t, `SELECT COUNT(*) FROM parzellen WHERE (id, nummer, paechter_name) IN (VALUES (1,'A1','Eins'),(2,'A2','Zwei'),(3,'A3','Drei'))`); n != 3 {
		t.Errorf("Bestand verändert: nur %d von 3 Parzellen wie erwartet", n)
	}

	apfelID := csvTestZaehlen(t, `SELECT id FROM obstarten WHERE name = 'Apfel'`)
	report = csvTestMussImportieren(t, s, "obstarten", obstartenKopf+"4711;Apfel;E1;Stück;1;1;;Ja\n")
	if report.ErrorRows != 1 || csvTestZaehlen(t, `SELECT id FROM obstarten WHERE name = 'Apfel'`) != apfelID {
		t.Errorf("Obstart mit fremder ID ersetzt: %+v", report)
	}

	report = csvTestMussImportieren(t, s, "zieranpflanzungen", zierKopf+"4711;Rasenflächen;F8;1;;;Ja\n")
	if report.ErrorRows != 1 || csvTestZaehlen(t, `SELECT COUNT(*) FROM zieranpflanzungen WHERE id = 4711`) != 0 {
		t.Errorf("Zieranpflanzung mit fremder ID ersetzt: %+v", report)
	}
}

func TestImportLeereIDLegtNeueDatensaetzeAn(t *testing.T) {
	s := csvTestDB(t)
	report := csvTestMussImportieren(t, s, "parzellen", alterParzellenKopf+
		";N1;100;KGV;;;;;;\n;N2;200;KGV;;;;;;\n")
	if report.ImportedRows != 2 {
		t.Fatalf("Bericht = %+v", report)
	}
	parzellen, err := models.GetAllParzellen()
	if err != nil {
		t.Fatalf("Parzellen nach dem Import nicht lesbar: %v", err)
	}
	if len(parzellen) != 2 || parzellen[0].ID <= 0 || parzellen[1].ID <= 0 {
		t.Errorf("Parzellen = %+v", parzellen)
	}
	for _, p := range parzellen {
		if p.ErstelltAm.IsZero() {
			t.Errorf("Parzelle %s ohne Anlagedatum", p.Nummer)
		}
	}
}

// Unlesbare Werte sind Zeilenfehler mit Zeile und Spalte und dürfen nie als 0
// oder leer gespeichert werden.
func TestImportMeldetUngueltigeWerte(t *testing.T) {
	cases := []struct {
		name, table, kopf, zeile, spalte string
	}{
		{"ID kein Zahlwert", "parzellen", alterParzellenKopf, "abc;X1;1;KGV;;;;;;", "ID"},
		{"ID null", "parzellen", alterParzellenKopf, "0;X1;1;KGV;;;;;;", "ID"},
		{"ID negativ", "parzellen", alterParzellenKopf, "-4;X1;1;KGV;;;;;;", "ID"},
		{"Nummer fehlt", "parzellen", alterParzellenKopf, ";;1;KGV;;;;;;", "Nummer"},
		{"Größe unlesbar", "parzellen", alterParzellenKopf, ";X1;1.234,5;KGV;;;;;;", "Groesse"},
		{"Größe leer", "parzellen", alterParzellenKopf, ";X1;;KGV;;;;;;", "Groesse"},
		{"Größe negativ", "parzellen", alterParzellenKopf, ";X1;-5;KGV;;;;;;", "Groesse"},
		{"Größe NaN", "parzellen", alterParzellenKopf, ";X1;NaN;KGV;;;;;;", "Groesse"},
		{"Größe unendlich", "parzellen", alterParzellenKopf, ";X1;Inf;KGV;;;;;;", "Groesse"},
		{"Kündigung unlesbar", "parzellen", alterParzellenKopf, ";X1;1;KGV;;;;;demnächst;", "Kuendigung_Datum"},
		{"Anlagedatum unlesbar", "parzellen", alterParzellenKopf, ";X1;1;KGV;;;;;;31.02.2024", "Erstellt_Am"},
		{"Obstpreis unlesbar", "obstarten", obstartenKopf, ";X1;E1;Stück;teuer;1;;Ja", "Standardpreis"},
		{"Obstpreis negativ", "obstarten", obstartenKopf, ";X1;E1;Stück;-1;1;;Ja", "Standardpreis"},
		{"Obstanzahl unlesbar", "obstarten", obstartenKopf, ";X1;E1;Stück;1;viele;;Ja", "Max_Anzahl"},
		{"Aktiv unlesbar", "obstarten", obstartenKopf, ";X1;E1;Stück;1;1;;vielleicht", "Aktiv"},
		{"Zierpreis leer", "zieranpflanzungen", zierKopf, ";X1;F1;;;;Ja", "Preis_Pro_QM"},
		{"Zierfläche unlesbar", "zieranpflanzungen", zierKopf, ";X1;F1;1;;groß;Ja", "Max_Flaeche"},
		{"Bauindex 0", "bauindex", bauindexKopf, "2030;0", "Bauindex"},
		{"Bauindex negativ", "bauindex", bauindexKopf, "2030;-1", "Bauindex"},
		{"Bauindex unlesbar", "bauindex", bauindexKopf, "2030;x", "Bauindex"},
		{"Jahr unlesbar", "bauindex", bauindexKopf, "MMXXX;44", "Jahr"},
		{"zu wenige Spalten", "bauindex", bauindexKopf, "2030", "Spalten"},
	}

	tabellen := map[string]string{"bauindex": "bauindex_tabelle"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := csvTestDB(t)
			tabelle := c.table
			if echte, ok := tabellen[c.table]; ok {
				tabelle = echte
			}
			vorher := csvTestZaehlen(t, "SELECT COUNT(*) FROM "+tabelle)

			report := csvTestMussImportieren(t, s, c.table, c.kopf+c.zeile+"\n")
			if report.ImportedRows != 0 || report.ErrorRows != 1 || len(report.Errors) != 1 {
				t.Fatalf("Bericht = %+v", report)
			}
			if !strings.Contains(report.Errors[0], "Zeile 2") || !strings.Contains(report.Errors[0], c.spalte) {
				t.Errorf("Meldung ohne Zeile/Spalte: %q", report.Errors[0])
			}
			if n := csvTestZaehlen(t, "SELECT COUNT(*) FROM "+tabelle); n != vorher {
				t.Errorf("fehlerhafte Zeile wurde gespeichert (%d statt %d Datensätze)", n, vorher)
			}
		})
	}
}

// Deutsches Excel schreibt Dezimalkomma und TT.MM.JJJJ.
func TestImportAkzeptiertDeutscheSchreibweise(t *testing.T) {
	s := csvTestDB(t)
	csvTestMussImportieren(t, s, "parzellen", alterParzellenKopf+";N1;350,5;KGV;;;;;31.12.2024;01.02.2020 10:30\r\n")
	csvTestMussImportieren(t, s, "obstarten", obstartenKopf+";Quitte;E1;Stück;27,50;3;;Ja\n")
	csvTestMussImportieren(t, s, "bauindex", bauindexKopf+"2030;44,9\n")

	parzellen, err := models.GetAllParzellen()
	if err != nil || len(parzellen) != 1 {
		t.Fatalf("Parzellen = %+v, %v", parzellen, err)
	}
	p := parzellen[0]
	if p.Groesse != 350.5 || p.KuendigungDatum == nil || p.KuendigungDatum.Format("2006-01-02") != "2024-12-31" ||
		p.ErstelltAm.Format("2006-01-02 15:04") != "2020-02-01 10:30" {
		t.Errorf("Parzelle = %+v", p)
	}
	if n := csvTestZaehlen(t, `SELECT COUNT(*) FROM obstarten WHERE name = 'Quitte' AND standardpreis = 27.5`); n != 1 {
		t.Error("Obstpreis mit Komma nicht übernommen")
	}
	if n := csvTestZaehlen(t, `SELECT COUNT(*) FROM bauindex_tabelle WHERE jahr = 2030 AND bauindex = 44.9`); n != 1 {
		t.Error("Bauindex mit Komma nicht übernommen")
	}
}

// csvTestStand liest alle importierbaren Tabellen über die Lesefunktionen der
// Anwendung bzw. vollständig aus der Datenbank.
func csvTestStand(t *testing.T) []interface{} {
	t.Helper()
	parzellen, err := models.GetAllParzellen()
	if err != nil {
		t.Fatal(err)
	}
	bauindex, err := models.GetAllBauindexEintraege()
	if err != nil {
		t.Fatal(err)
	}
	stand := []interface{}{parzellen, bauindex}
	for _, query := range []string{
		`SELECT quote(id)||quote(name)||quote(kategorie)||quote(einheit)||quote(standardpreis)||quote(max_anzahl)||quote(beschreibung)||quote(aktiv) FROM obstarten ORDER BY id`,
		`SELECT quote(id)||quote(name)||quote(kategorie)||quote(preis_pro_qm)||quote(beschreibung)||quote(max_flaeche)||quote(aktiv) FROM zieranpflanzungen ORDER BY id`,
	} {
		rows, err := models.DB.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		var zeilen []string
		for rows.Next() {
			var zeile string
			if err := rows.Scan(&zeile); err != nil {
				t.Fatal(err)
			}
			zeilen = append(zeilen, zeile)
		}
		rows.Close()
		stand = append(stand, zeilen)
	}
	return stand
}

// Ein Export muss sich unverändert wieder einspielen lassen - in dieselbe
// Datenbank und in eine leere.
func TestExportImportIstVerlustfrei(t *testing.T) {
	s := csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, email, telefon, notizen, paechter_strasse, paechter_hausnr, paechter_plz, paechter_ort, paechter_adress, kuendigung_datum, erstellt_am)
		VALUES (3, 'A3', 350.55, 'KGV "Nord"; e.V.', 'Müller', 'm@example.org', '+49 170 1', ?, 'Weg', '3a', '01067', 'Dresden', 'Weg 3a, 01067 Dresden', '2024-12-31 00:00:00+00:00', '2020-05-01 08:09:10'),
		       (5, '-5', 0, 'KGV', '''=schon geschützt', '@home', '''normales Apostroph', '''''+doppelt', '', '', '', '', 'Freitext-Adresse 1', NULL, '2021-01-01 00:00:00')`,
		"=1+1\r\nzweite Zeile; mit \"Zitat\"\nletzte\r\n")
	csvTestExec(t, `INSERT INTO obstarten (id, name, kategorie, einheit, standardpreis, max_anzahl, beschreibung, aktiv) VALUES (90, '+Neu', 'E1', 'Stück', 12.345, 7, '-', 0)`)
	csvTestExec(t, `INSERT INTO zieranpflanzungen (id, name, kategorie, preis_pro_qm, beschreibung, max_flaeche, aktiv) VALUES (90, '@Zier', 'F1', 0.125, '=x', 12, 0)`)
	csvTestExec(t, `INSERT INTO bauindex_tabelle (jahr, bauindex) VALUES (2031, 45.67)`)
	vorher := csvTestStand(t)

	dateien := map[string]string{}
	for table, export := range map[string]func() (string, error){
		"parzellen": s.ExportParzellen, "obstarten": s.ExportObstarten,
		"zieranpflanzungen": s.ExportZieranpflanzungen, "bauindex": s.ExportBauindex,
	} {
		name, err := export()
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(filepath.Join("exports", name))
		if err != nil {
			t.Fatal(err)
		}
		dateien[table] = string(content)
	}

	einspielen := func() {
		t.Helper()
		for table, content := range dateien {
			if report := csvTestMussImportieren(t, s, table, content); report.ErrorRows != 0 {
				t.Fatalf("Import %s: %+v", table, report)
			}
		}
		for i, stand := range csvTestStand(t) {
			if !reflect.DeepEqual(vorher[i], stand) {
				t.Errorf("Stand weicht ab:\nvorher  %q\nnachher %q", vorher[i], stand)
			}
		}
	}

	einspielen()

	csvTestDBOeffnen(t, "leer.db")
	for _, table := range []string{"obstarten", "zieranpflanzungen", "bauindex_tabelle"} {
		csvTestExec(t, "DELETE FROM "+table)
	}
	einspielen()
}

// Ein unlesbarer Datensatz darf nicht einfach im Export fehlen.
func TestExportMeldetLesefehler(t *testing.T) {
	s := csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (nummer, groesse, verein) VALUES ('A1', 'kaputt', 'KGV')`)

	if name, err := s.ExportParzellen(); err == nil {
		t.Errorf("Export %s ohne Fehlermeldung trotz unlesbarer Zeile", name)
	}
	if _, err := s.ExportAllData(); err == nil {
		t.Error("Vollständiger Export ohne Fehlermeldung trotz unlesbarer Zeile")
	}
	if dateien, _ := filepath.Glob("exports/parzellen_*.csv"); len(dateien) != 0 {
		t.Errorf("unvollständige Exportdatei bleibt liegen: %v", dateien)
	}
}

// volleDatei nimmt wie eine volle Platte nur begrenzt viele Bytes an.
type volleDatei struct{ frei int }

func (v *volleDatei) Write(p []byte) (int, error) {
	if len(p) > v.frei {
		return 0, errors.New("kein Speicherplatz")
	}
	v.frei -= len(p)
	return len(p), nil
}

func TestExportMeldetSchreibfehler(t *testing.T) {
	csvTestDB(t)
	// Es passt nichts, nur das BOM (der Fehler zeigt sich erst beim letzten
	// Flush) oder nur ein Teil der Daten.
	for _, c := range []struct{ frei, zeilen int }{{0, 1}, {len(utf8BOM), 1}, {4099, 2000}} {
		rows, err := models.DB.Query(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT i FROM n`, c.zeilen)
		if err != nil {
			t.Fatal(err)
		}
		err = writeCSV(&volleDatei{frei: c.frei}, []string{"Nr"}, rows, func(rows *sql.Rows) ([]string, error) {
			var wert string
			err := rows.Scan(&wert)
			return []string{wert}, err
		})
		rows.Close()
		if err == nil {
			t.Errorf("Schreibfehler nach %d Bytes nicht gemeldet", c.frei)
		}
	}
}

// NULL-Werte aus Altbeständen gehören in den Export, nicht in den Papierkorb.
func TestExportEnthaeltAltbestandMitNull(t *testing.T) {
	s := csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (nummer, groesse, verein) VALUES ('ALT', 1, 'KGV')`)
	name, err := s.ExportParzellen()
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join("exports", name))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "ALT") {
		t.Errorf("Parzelle fehlt im Export: %q", content)
	}
}

func TestRechnungsdatenMeldenLesefehler(t *testing.T) {
	csvTestDB(t)
	csvTestExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name) VALUES (1, 'A1', 1, 'KGV', '')`)
	csvTestExec(t, `UPDATE parzellen SET email='', telefon='', notizen='', paechter_strasse='', paechter_hausnr='', paechter_plz='', paechter_ort='', paechter_adress=''`)
	csvTestExec(t, `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten, noten) VALUES (1, 1, 2024, 1, 10, '')`)
	csvTestExec(t, `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten, noten) VALUES (1, 1, 2024, 1, 'kaputt', '')`)

	if _, err := LoadInvoiceDocumentData(1, 1, 2024, "both"); err == nil {
		t.Error("Rechnung nur über Wasser statt Fehlermeldung bei unlesbaren Stromdaten")
	}
	csvTestExec(t, `UPDATE strom SET kosten = 1`)
	csvTestExec(t, `UPDATE wasser SET kosten = 'kaputt'`)
	if _, err := LoadInvoiceDocumentData(1, 1, 2024, "both"); err == nil {
		t.Error("Rechnung nur über Strom statt Fehlermeldung bei unlesbaren Wasserdaten")
	}
}
