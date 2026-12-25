package services

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/models"
	"github.com/mattn/go-sqlite3"
)

// utf8BOM steht am Anfang jeder Exportdatei, damit Excel UTF-8 erkennt.
const utf8BOM = "\uFEFF"

type CSVService struct {
	exportDir string
	archiv    *zip.Writer // gesetzt beim Komplettexport: Ziel statt eigener Dateien
}

type CSVImportReport struct {
	Table        string
	TotalRows    int
	ImportedRows int
	ErrorRows    int
	Errors       []string
}

type CSVHealthReport struct {
	ForeignKeyOK  bool
	ForeignKeyMsg string
	Counts        map[string]int
}

// writeCSVRecord schreibt eine Datenzeile und entschaerft dabei jedes Feld.
func writeCSVRecord(writer *csv.Writer, record []string) error {
	sanitized := make([]string, len(record))
	for i, value := range record {
		sanitized[i] = sanitizeCSVValue(value)
	}
	return writer.Write(sanitized)
}

// sanitizeCSVValue verhindert Formel-Injektion: Excel wertet Felder, die mit
// "=", "+", "-", "@" oder einem Steuerzeichen beginnen, beim Oeffnen als
// Formel aus. Ein vorangestelltes Apostroph macht daraus wieder Text. Die
// Exporte sind ausdruecklich fuer Excel gedacht (BOM, Semikolon als Trenner),
// deshalb ist genau dieser Weg vorgezeichnet.
func sanitizeCSVValue(value string) string {
	if istFormelartig(value) {
		return "'" + value
	}
	return value
}

// unsanitizeCSVValue entfernt beim Import genau das Apostroph wieder, das
// sanitizeCSVValue vorangestellt hat.
func unsanitizeCSVValue(value string) string {
	if strings.HasPrefix(value, "'") && istFormelartig(value) {
		return value[1:]
	}
	return value
}

// istFormelartig erkennt Felder, die Excel als Formel auswertet - auch hinter
// bereits vorhandenen Apostrophen. Nur so bleibt ein Text, der selbst mit "'="
// beginnt, nach Export und Import unveraendert.
func istFormelartig(value string) bool {
	value = strings.TrimLeft(value, "'")
	if value == "" {
		return false
	}

	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return true
	}
	return false
}

// NewCSVService richtet das Exportverzeichnis ein. Exporte enthalten
// Pächterdaten im Klartext und sind nur für das Konto der Anwendung lesbar;
// Chmod holt das für Verzeichnisse aus früheren Versionen nach.
func NewCSVService() *CSVService {
	exportDir := "exports"
	err := os.MkdirAll(exportDir, 0700)
	if err == nil {
		err = os.Chmod(exportDir, 0700)
	}
	if err != nil {
		log.Printf("ERROR: Exportverzeichnis: %v", err)
	}
	return &CSVService{exportDir: exportDir}
}

// Export-Funktionen

// ExportAllData schreibt alle exportierbaren Tabellen in eine ZIP-Datei. Fehlt
// eine Tabelle, scheitert der ganze Export.
func (s *CSVService) ExportAllData() (string, error) {
	return s.neueDatei("gesamtexport", "zip", func(file io.Writer) error {
		archiv := zip.NewWriter(file)
		inArchiv := &CSVService{exportDir: s.exportDir, archiv: archiv}
		for _, export := range []func() (string, error){
			inArchiv.ExportParzellen,
			inArchiv.ExportWertermittlungen,
			inArchiv.ExportObstarten,
			inArchiv.ExportZieranpflanzungen,
			inArchiv.ExportBauindex,
		} {
			if name, err := export(); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		return archiv.Close()
	})
}

// neueDatei legt eine Exportdatei mit eindeutigem Namen an (CreateTemp vergibt
// die Rechte 0600) und füllt sie. Jeder Lese- oder Schreibfehler bricht den
// Export ab und entfernt die angefangene Datei - eine unvollständige Datei darf
// nicht wie ein gültiger Export aussehen.
func (s *CSVService) neueDatei(name, endung string, schreiben func(io.Writer) error) (string, error) {
	file, err := os.CreateTemp(s.exportDir, fmt.Sprintf("%s_%s_*.%s", name, time.Now().Format("2006-01-02_15-04-05"), endung))
	if err != nil {
		return "", err
	}

	err = schreiben(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}

	log.Printf("Export erstellt: %s", filepath.Base(file.Name()))
	return filepath.Base(file.Name()), nil
}

// parzellenBasisHeaders sind die Spalten, die jede Parzellen-Datei enthält.
// parzellenAdressHeaders kamen später hinzu: ältere Dateien ohne sie bleiben
// importierbar und lassen vorhandene Adressen unverändert.
var (
	parzellenBasisHeaders = []string{
		"ID", "Nummer", "Groesse", "Verein", "Paechter_Name",
		"Email", "Telefon", "Notizen", "Kuendigung_Datum", "Erstellt_Am",
	}
	parzellenAdressHeaders = []string{
		"Paechter_Strasse", "Paechter_Hausnr", "Paechter_PLZ", "Paechter_Ort", "Paechter_Adress",
	}
	obstartenHeaders = []string{
		"ID", "Name", "Kategorie", "Einheit", "Standardpreis",
		"Max_Anzahl", "Beschreibung", "Aktiv",
	}
	zieranpflanzungenHeaders = []string{
		"ID", "Name", "Kategorie", "Preis_Pro_QM",
		"Beschreibung", "Max_Flaeche", "Aktiv",
	}
	bauindexHeaders = []string{"Jahr", "Bauindex"}
)

// exportCSV schreibt das Ergebnis der Abfrage als CSV-Datei ins
// Exportverzeichnis oder in das Archiv des Komplettexports.
func (s *CSVService) exportCSV(name string, headers []string, query string, toRecord func(*sql.Rows) ([]string, error)) (string, error) {
	rows, err := models.DB.Query(query)
	if err != nil {
		return name, err
	}
	defer rows.Close()

	if s.archiv != nil {
		out, err := s.archiv.CreateHeader(&zip.FileHeader{Name: name + ".csv", Method: zip.Deflate, Modified: time.Now()})
		if err != nil {
			return name, err
		}
		return name, writeCSV(out, headers, rows, toRecord)
	}
	return s.neueDatei(name, "csv", func(file io.Writer) error {
		return writeCSV(file, headers, rows, toRecord)
	})
}

// writeCSV schreibt BOM, Kopfzeile und alle Datenzeilen und meldet den ersten
// aufgetretenen Fehler.
func writeCSV(out io.Writer, headers []string, rows *sql.Rows, toRecord func(*sql.Rows) ([]string, error)) error {
	// UTF-8 BOM für Excel-Kompatibilität
	if _, err := io.WriteString(out, utf8BOM); err != nil {
		return err
	}

	writer := csv.NewWriter(out)
	writer.Comma = ';' // Semikolon für deutsche Excel-Version
	if err := writer.Write(headers); err != nil {
		return err
	}

	for rows.Next() {
		record, err := toRecord(rows)
		if err != nil {
			return err
		}
		if err := writeCSVRecord(writer, record); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	writer.Flush()
	return writer.Error()
}

func (s *CSVService) ExportParzellen() (string, error) {
	headers := append(append([]string{}, parzellenBasisHeaders...), parzellenAdressHeaders...)
	query := `SELECT id, nummer, groesse, verein, COALESCE(paechter_name, ''), COALESCE(email, ''), COALESCE(telefon, ''),
	                 COALESCE(notizen, ''), kuendigung_datum, erstellt_am,
	                 COALESCE(paechter_strasse, ''), COALESCE(paechter_hausnr, ''), COALESCE(paechter_plz, ''),
	                 COALESCE(paechter_ort, ''), COALESCE(paechter_adress, '')
	          FROM parzellen ORDER BY nummer`

	return s.exportCSV("parzellen", headers, query, func(rows *sql.Rows) ([]string, error) {
		var id int
		var nummer, verein, paechterName, email, telefon, notizen string
		var strasse, hausnr, plz, ort, adress string
		var groesse float64
		var kuendigungDatum, erstelltAm *time.Time

		if err := rows.Scan(&id, &nummer, &groesse, &verein, &paechterName,
			&email, &telefon, &notizen, &kuendigungDatum, &erstelltAm,
			&strasse, &hausnr, &plz, &ort, &adress); err != nil {
			return nil, err
		}

		return []string{
			strconv.Itoa(id),
			nummer,
			formatFloatForCSV(groesse, 1),
			verein,
			paechterName,
			email,
			telefon,
			notizen,
			formatTimeForCSV(kuendigungDatum),
			formatTimeForCSV(erstelltAm),
			strasse,
			hausnr,
			plz,
			ort,
			adress,
		}, nil
	})
}

func (s *CSVService) ExportWertermittlungen() (string, error) {
	headers := []string{
		"ID", "Parzelle_Nummer", "Datum", "Laube_Wert", "Baulichkeiten_Wert",
		"Obst_Wert", "Gemuese_Wert", "Zier_Wert", "Gesamt_Wert",
		"Manuell_Laube", "Begruendung_Laube", "Erstellt_Am",
	}

	// Daten mit JOIN laden
	query := `
		SELECT w.id, p.nummer, w.datum, w.laube_wert, w.baulichkeiten_wert,
		       w.obst_wert, w.gemuese_wert, w.zier_wert, w.gesamt_wert,
		       COALESCE(w.details, ''), w.erstellt_am
		FROM wertermittlungen w
		JOIN parzellen p ON w.parzelle_id = p.id
		ORDER BY w.datum DESC`

	return s.exportCSV("wertermittlungen", headers, query, func(rows *sql.Rows) ([]string, error) {
		var id int
		var parzelleNummer string
		var datum time.Time
		var erstelltAm *time.Time
		var laubeWert, baulichkeitenWert, obstWert, gemuseWert, zierWert, gesamtWert float64
		var detailsJSON string

		if err := rows.Scan(&id, &parzelleNummer, &datum, &laubeWert, &baulichkeitenWert,
			&obstWert, &gemuseWert, &zierWert, &gesamtWert, &detailsJSON, &erstelltAm); err != nil {
			return nil, err
		}

		// Details parsen für manuelle Laube-Info
		manuellLaube := "Nein"
		begruendung := ""

		// Vereinfachte Prüfung für manuelle Eingabe
		if strings.Contains(detailsJSON, `"manuell_eingegeben":true`) {
			manuellLaube = "Ja"
		}

		return []string{
			strconv.Itoa(id),
			parzelleNummer,
			datum.Format("2006-01-02"),
			fmt.Sprintf("%.2f", laubeWert),
			fmt.Sprintf("%.2f", baulichkeitenWert),
			fmt.Sprintf("%.2f", obstWert),
			fmt.Sprintf("%.2f", gemuseWert),
			fmt.Sprintf("%.2f", zierWert),
			fmt.Sprintf("%.2f", gesamtWert),
			manuellLaube,
			begruendung,
			formatTimeForCSV(erstelltAm),
		}, nil
	})
}

func (s *CSVService) ExportObstarten() (string, error) {
	query := `SELECT id, name, kategorie, einheit, standardpreis, COALESCE(max_anzahl, 999), COALESCE(beschreibung, ''), aktiv FROM obstarten ORDER BY kategorie, name`

	return s.exportCSV("obstarten", obstartenHeaders, query, func(rows *sql.Rows) ([]string, error) {
		var id, maxAnzahl int
		var name, kategorie, einheit, beschreibung string
		var standardpreis float64
		var aktiv bool

		if err := rows.Scan(&id, &name, &kategorie, &einheit, &standardpreis, &maxAnzahl, &beschreibung, &aktiv); err != nil {
			return nil, err
		}

		return []string{
			strconv.Itoa(id),
			name,
			kategorie,
			einheit,
			formatFloatForCSV(standardpreis, 2),
			strconv.Itoa(maxAnzahl),
			beschreibung,
			boolToString(aktiv),
		}, nil
	})
}

func (s *CSVService) ExportZieranpflanzungen() (string, error) {
	query := `SELECT id, name, kategorie, preis_pro_qm, COALESCE(beschreibung, ''), max_flaeche, aktiv FROM zieranpflanzungen ORDER BY kategorie, name`

	return s.exportCSV("zieranpflanzungen", zieranpflanzungenHeaders, query, func(rows *sql.Rows) ([]string, error) {
		var id int
		var name, kategorie, beschreibung string
		var preisProQM float64
		var maxFlaeche *int
		var aktiv bool

		if err := rows.Scan(&id, &name, &kategorie, &preisProQM, &beschreibung, &maxFlaeche, &aktiv); err != nil {
			return nil, err
		}

		maxFlaecheStr := ""
		if maxFlaeche != nil {
			maxFlaecheStr = strconv.Itoa(*maxFlaeche)
		}

		return []string{
			strconv.Itoa(id),
			name,
			kategorie,
			formatFloatForCSV(preisProQM, 2),
			beschreibung,
			maxFlaecheStr,
			boolToString(aktiv),
		}, nil
	})
}

func (s *CSVService) ExportBauindex() (string, error) {
	query := `SELECT jahr, bauindex FROM bauindex_tabelle ORDER BY jahr DESC`

	return s.exportCSV("bauindex", bauindexHeaders, query, func(rows *sql.Rows) ([]string, error) {
		var jahr int
		var bauindex float64

		if err := rows.Scan(&jahr, &bauindex); err != nil {
			return nil, err
		}

		return []string{
			strconv.Itoa(jahr),
			formatFloatForCSV(bauindex, 1),
		}, nil
	})
}

// Import-Funktionen

func (s *CSVService) ImportFromFile(fileHeader *multipart.FileHeader, tableName string) (*CSVImportReport, error) {
	file, err := fileHeader.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte(utf8BOM))

	// encoding/csv verkürzt "\r\n" auch innerhalb von Feldern zu "\n". Endet
	// schon die Kopfzeile ohne "\r" (so schreibt sie der eigene Export), gehört
	// jedes "\r\n" zu einem mehrzeiligen Feld wie den Notizen und wird durch
	// das Verdoppeln des "\r" unverändert gelesen.
	if kopf, _, _ := bytes.Cut(data, []byte("\n")); !bytes.HasSuffix(kopf, []byte("\r")) {
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\r\r\n"))
	}

	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = ';' // Deutsche CSV-Konvention
	reader.LazyQuotes = true
	reader.FieldsPerRecord = -1 // Abweichende Spaltenzahl ist ein Zeilenfehler

	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV-Parsing-Fehler: %v", err)
	}

	if len(records) < 2 {
		return nil, fmt.Errorf("CSV-Datei muss mindestens Header und eine Datenzeile enthalten")
	}

	// Header validieren und Import durchführen
	switch tableName {
	case "parzellen":
		return s.importParzellen(records)
	case "obstarten":
		return s.importObstarten(records)
	case "zieranpflanzungen":
		return s.importZieranpflanzungen(records)
	case "bauindex":
		return s.importBauindex(records)
	default:
		return nil, fmt.Errorf("unbekannte Tabelle: %s", tableName)
	}
}

// csvZeile liest die Felder einer Datenzeile und sammelt dabei alle Fehler,
// damit ein unlesbarer Wert nie als 0 oder leer in der Datenbank landet.
type csvZeile struct {
	headers []string
	felder  []string
	fehler  []string
}

func (z *csvZeile) melden(spalte int, erwartet string) {
	z.fehler = append(z.fehler, fmt.Sprintf("Spalte %s: \"%s\" ist %s", z.headers[spalte], z.felder[spalte], erwartet))
}

func (z *csvZeile) leer(spalte int) bool {
	return strings.TrimSpace(z.felder[spalte]) == ""
}

func (z *csvZeile) text(spalte int) string {
	return z.felder[spalte]
}

func (z *csvZeile) pflichttext(spalte int) string {
	if z.leer(spalte) {
		z.melden(spalte, "leer, der Wert ist erforderlich")
	}
	return z.felder[spalte]
}

func (z *csvZeile) dezimalzahl(spalte int) float64 {
	wert, err := ParseLocalizedFloat(z.felder[spalte])
	if err != nil || wert < 0 {
		z.melden(spalte, "keine gültige Zahl ab 0")
	}
	return wert
}

func (z *csvZeile) ganzzahl(spalte, minimum int) int {
	wert, err := strconv.Atoi(strings.TrimSpace(z.felder[spalte]))
	if err != nil || wert < minimum {
		z.melden(spalte, fmt.Sprintf("keine gültige ganze Zahl ab %d", minimum))
	}
	return wert
}

// ganzzahlOderNull liefert für ein leeres Feld nil, also NULL in der Datenbank.
func (z *csvZeile) ganzzahlOderNull(spalte, minimum int) *int {
	if z.leer(spalte) {
		return nil
	}
	wert := z.ganzzahl(spalte, minimum)
	return &wert
}

func (z *csvZeile) zeitpunktOderNull(spalte int) *time.Time {
	wert, err := parseTimeFromCSV(z.felder[spalte])
	if err != nil {
		z.melden(spalte, "kein gültiges Datum (JJJJ-MM-TT oder TT.MM.JJJJ)")
	}
	return wert
}

func (z *csvZeile) jaNein(spalte int) bool {
	wert, err := stringToBool(z.felder[spalte])
	if err != nil {
		z.melden(spalte, "weder Ja noch Nein")
	}
	return wert
}

// importRows übernimmt alle Datenzeilen in einer Transaktion. Fehlerhafte
// Zeilen werden mit Zeilennummer gemeldet und ändern nichts, die übrigen werden
// übernommen. Zeilenfehler sind unlesbare Werte und verletzte Constraints;
// alle anderen Datenbankfehler verwerfen den gesamten Import.
//
// Die Upserts lösen Konflikte bewusst nur über den Primärschlüssel auf: ein
// REPLACE würde die Zeile löschen und damit per ON DELETE CASCADE auch
// Inspektionen, Wertermittlungen und Abrechnungsdaten.
func importRows(table string, records [][]string, upsert string, params func(z *csvZeile) []interface{}) (*CSVImportReport, error) {
	headers := records[0]
	report := &CSVImportReport{Table: table, TotalRows: len(records) - 1}

	// Transaktion für Bulk-Import
	tx, err := models.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(upsert)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	for i, record := range records[1:] {
		fehler := ""
		if len(record) != len(headers) {
			fehler = fmt.Sprintf("%d statt %d Spalten", len(record), len(headers))
		} else {
			felder := make([]string, len(record))
			for j, value := range record {
				felder[j] = unsanitizeCSVValue(value)
			}
			zeile := &csvZeile{headers: headers, felder: felder}
			args := params(zeile)
			fehler = strings.Join(zeile.fehler, "; ")

			if fehler == "" {
				_, err := stmt.Exec(args...)
				var sqliteErr sqlite3.Error
				switch {
				case err == nil:
				case errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique:
					// Eindeutig ist neben der ID nur Nummer bzw. Name in Spalte 2.
					fehler = fmt.Sprintf("Spalte %s: \"%s\" gehört bereits zu einem Datensatz mit anderer ID", headers[1], felder[1])
				case errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint:
					fehler = err.Error()
				default:
					return nil, fmt.Errorf("Zeile %d: %w", i+2, err)
				}
			}
		}

		if fehler != "" {
			log.Printf("Import %s, Zeile %d nicht übernommen", table, i+2)
			report.ErrorRows++
			report.Errors = append(report.Errors, fmt.Sprintf("Zeile %d: %s", i+2, fehler))
			continue
		}
		report.ImportedRows++
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	log.Printf("Import %s abgeschlossen: %d Datensätze übernommen, %d fehlerhaft", table, report.ImportedRows, report.ErrorRows)
	return report, nil
}

func (s *CSVService) importParzellen(records [][]string) (*CSVImportReport, error) {
	alleHeaders := append(append([]string{}, parzellenBasisHeaders...), parzellenAdressHeaders...)
	mitAdresse := validateHeaders(records[0], alleHeaders)
	if !mitAdresse && !validateHeaders(records[0], parzellenBasisHeaders) {
		return nil, fmt.Errorf("ungültige Header. Erwartet: %v", alleHeaders)
	}

	// Fehlt das Anlagedatum oder die Adresse in der Datei (NULL), bleibt der
	// vorhandene Wert stehen.
	upsert := `INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, email, telefon, notizen, kuendigung_datum, erstellt_am,
	                                  paechter_strasse, paechter_hausnr, paechter_plz, paechter_ort, paechter_adress)
	           VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, COALESCE(?10, CURRENT_TIMESTAMP),
	                   COALESCE(?11, ''), COALESCE(?12, ''), COALESCE(?13, ''), COALESCE(?14, ''), COALESCE(?15, ''))
	           ON CONFLICT(id) DO UPDATE SET
	               nummer = excluded.nummer, groesse = excluded.groesse, verein = excluded.verein,
	               paechter_name = excluded.paechter_name, email = excluded.email, telefon = excluded.telefon,
	               notizen = excluded.notizen, kuendigung_datum = excluded.kuendigung_datum,
	               erstellt_am = COALESCE(?10, erstellt_am),
	               paechter_strasse = COALESCE(?11, paechter_strasse), paechter_hausnr = COALESCE(?12, paechter_hausnr),
	               paechter_plz = COALESCE(?13, paechter_plz), paechter_ort = COALESCE(?14, paechter_ort),
	               paechter_adress = COALESCE(?15, paechter_adress)`

	return importRows("parzellen", records, upsert, func(z *csvZeile) []interface{} {
		args := []interface{}{
			z.ganzzahlOderNull(0, 1), z.pflichttext(1), z.dezimalzahl(2), z.text(3), z.text(4),
			z.text(5), z.text(6), z.text(7), z.zeitpunktOderNull(8), z.zeitpunktOderNull(9),
		}
		if !mitAdresse {
			return append(args, nil, nil, nil, nil, nil)
		}

		// Wie beim Speichern über das Formular wird die Rechnungsadresse aus
		// den Einzelfeldern abgeleitet, sobald diese gefüllt sind.
		p := models.Parzelle{
			PaechterStrasse: z.text(10), PaechterHausnr: z.text(11), PaechterPLZ: z.text(12),
			PaechterOrt: z.text(13), PaechterAdress: z.text(14),
		}
		p.SyncInvoiceAddress()
		return append(args, p.PaechterStrasse, p.PaechterHausnr, p.PaechterPLZ, p.PaechterOrt, p.PaechterAdress)
	})
}

func (s *CSVService) importObstarten(records [][]string) (*CSVImportReport, error) {
	if !validateHeaders(records[0], obstartenHeaders) {
		return nil, fmt.Errorf("ungültige Header. Erwartet: %v", obstartenHeaders)
	}

	upsert := `INSERT INTO obstarten (id, name, kategorie, einheit, standardpreis, max_anzahl, beschreibung, aktiv)
	           VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	           ON CONFLICT(id) DO UPDATE SET
	               name = excluded.name, kategorie = excluded.kategorie, einheit = excluded.einheit,
	               standardpreis = excluded.standardpreis, max_anzahl = excluded.max_anzahl,
	               beschreibung = excluded.beschreibung, aktiv = excluded.aktiv`

	return importRows("obstarten", records, upsert, func(z *csvZeile) []interface{} {
		return []interface{}{
			z.ganzzahlOderNull(0, 1), z.pflichttext(1), z.text(2), z.text(3),
			z.dezimalzahl(4), z.ganzzahl(5, 0), z.text(6), z.jaNein(7),
		}
	})
}

func (s *CSVService) importZieranpflanzungen(records [][]string) (*CSVImportReport, error) {
	if !validateHeaders(records[0], zieranpflanzungenHeaders) {
		return nil, fmt.Errorf("ungültige Header. Erwartet: %v", zieranpflanzungenHeaders)
	}

	upsert := `INSERT INTO zieranpflanzungen (id, name, kategorie, preis_pro_qm, beschreibung, max_flaeche, aktiv)
	           VALUES (?, ?, ?, ?, ?, ?, ?)
	           ON CONFLICT(id) DO UPDATE SET
	               name = excluded.name, kategorie = excluded.kategorie, preis_pro_qm = excluded.preis_pro_qm,
	               beschreibung = excluded.beschreibung, max_flaeche = excluded.max_flaeche, aktiv = excluded.aktiv`

	return importRows("zieranpflanzungen", records, upsert, func(z *csvZeile) []interface{} {
		return []interface{}{
			z.ganzzahlOderNull(0, 1), z.pflichttext(1), z.text(2), z.dezimalzahl(3),
			z.text(4), z.ganzzahlOderNull(5, 0), z.jaNein(6),
		}
	})
}

func (s *CSVService) importBauindex(records [][]string) (*CSVImportReport, error) {
	if !validateHeaders(records[0], bauindexHeaders) {
		return nil, fmt.Errorf("ungültige Header. Erwartet: %v", bauindexHeaders)
	}

	upsert := `INSERT INTO bauindex_tabelle (jahr, bauindex) VALUES (?, ?)
	           ON CONFLICT(jahr) DO UPDATE SET bauindex = excluded.bauindex`

	return importRows("bauindex", records, upsert, func(z *csvZeile) []interface{} {
		jahr := z.ganzzahl(0, 1)
		bauindex, err := ParseLocalizedFloat(z.felder[1])
		if err != nil || bauindex <= 0 {
			z.melden(1, "kein gültiger Bauindex größer als 0")
		}
		return []interface{}{jahr, bauindex}
	})
}

func (s *CSVService) VerifyCSVHealth() (*CSVHealthReport, error) {
	report := &CSVHealthReport{
		Counts: map[string]int{},
	}

	countTables := []string{"parzellen", "inspektionen", "wertermittlungen", "obstarten", "zieranpflanzungen", "bauindex_tabelle"}
	for _, table := range countTables {
		var count int
		if err := models.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			return nil, err
		}
		report.Counts[table] = count
	}

	rows, err := models.DB.Query("PRAGMA foreign_key_check")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	if rows.Next() {
		report.ForeignKeyOK = false
		report.ForeignKeyMsg = "Foreign-Key-Verletzungen gefunden"
		return report, nil
	}

	report.ForeignKeyOK = true
	report.ForeignKeyMsg = "Keine Foreign-Key-Verletzungen"
	return report, nil
}

// Hilfsfunktionen

func formatTimeForCSV(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format("2006-01-02 15:04:05")
}

// parseTimeFromCSV liest einen Zeitpunkt; ein leeres Feld ergibt nil. Die
// deutschen Schreibweisen entstehen, wenn Excel die Datei neu speichert.
func parseTimeFromCSV(s string) (*time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}

	formats := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
		"2.1.2006 15:04:05",
		"2.1.2006 15:04",
		"2.1.2006",
	}

	for _, format := range formats {
		if t, err := time.Parse(format, s); err == nil {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("unbekanntes Datumsformat: %s", s)
}

// formatFloatForCSV gibt eine Zahl ohne Genauigkeitsverlust aus, mindestens
// aber mit der angegebenen Zahl an Nachkommastellen.
func formatFloatForCSV(value float64, minDecimals int) string {
	exact := strconv.FormatFloat(value, 'f', -1, 64)
	if _, decimals, _ := strings.Cut(exact, "."); len(decimals) >= minDecimals {
		return exact
	}
	return strconv.FormatFloat(value, 'f', minDecimals, 64)
}

// ParseLocalizedFloat liest eine Zahl mit Punkt oder Komma als Dezimalzeichen.
// "NaN" und "Inf" versteht strconv zwar, sie sind hier aber nie gemeint.
func ParseLocalizedFloat(raw string) (float64, error) {
	normalized := strings.TrimSpace(raw)
	normalized = strings.ReplaceAll(normalized, ",", ".")
	value, err := strconv.ParseFloat(normalized, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("keine endliche Zahl: %s", raw)
	}
	return value, nil
}

func boolToString(b bool) string {
	if b {
		return "Ja"
	}
	return "Nein"
}

func stringToBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ja", "true", "1", "wahr":
		return true, nil
	case "nein", "false", "0", "falsch":
		return false, nil
	}
	return false, fmt.Errorf("weder Ja noch Nein: %s", s)
}

func validateHeaders(actual, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}

	for i, header := range expected {
		if i >= len(actual) || strings.TrimSpace(actual[i]) != header {
			return false
		}
	}
	return true
}
