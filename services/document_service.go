package services

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/models"

	"github.com/jung-kurt/gofpdf"
)

// WertermittlungHinweisText steht auf jedem Wertermittlungsprotokoll.
const WertermittlungHinweisText = "Gutachterliche Wertermittlung erstattet unabhängig davon, ob ein Rechtsanspruch auf Entschädigung besteht.\n" +
	"Der scheidende Pächter hat das Recht, binnen 2 Wochen nach Erhalt gegen die Wertermittlung des Vereins Einspruch beim Vereinsvorstand einzulegen und eine erneute Wertermittlung durch die Bezirks-Wertermittler zu verlangen (Satzung)."

type InvoiceDocumentData struct {
	Parzelle  *models.Parzelle
	Org       *models.OrganizationSettings
	Month     int
	Year      int
	Type      string
	Wasser    *models.Wasser
	Strom     *models.Strom
	Paechter  *models.PaechterStand // Pächter bei der Erfassung, nil = nicht erfasst
	Generated time.Time
}

// ErrVerschiedenePaechter verhindert eine gemeinsame Rechnung über Ablesungen,
// die nicht demselben Pächter gehören.
var ErrVerschiedenePaechter = errors.New("Wasser und Strom dieses Zeitraums sind mit unterschiedlichen Pächterdaten erfasst. Bitte rufen Sie die beiden Rechnungen einzeln ab.")

// LoadInvoiceDocumentData lädt die Ablesungen eines Zeitraums. Der Pächter
// der Rechnung ist der zum Zeitpunkt der Erfassung, nicht der heutige.
func LoadInvoiceDocumentData(parzelleID, month, year int, invoiceType string) (*InvoiceDocumentData, error) {
	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		return nil, err
	}

	org, err := models.GetOrganizationSettings()
	if err != nil {
		return nil, err
	}

	data := &InvoiceDocumentData{
		Parzelle:  parzelle,
		Org:       org,
		Month:     month,
		Year:      year,
		Type:      invoiceType,
		Generated: time.Now(),
	}

	wasserRecords, err := models.GetWasserByParzelle(parzelleID)
	if err != nil {
		return nil, err
	}
	for _, record := range wasserRecords {
		if record.Monat == month && record.Jahr == year {
			copy := record
			data.Wasser = &copy
			break
		}
	}

	stromRecords, err := models.GetStromByParzelle(parzelleID)
	if err != nil {
		return nil, err
	}
	for _, record := range stromRecords {
		if record.Monat == month && record.Jahr == year {
			copy := record
			data.Strom = &copy
			break
		}
	}

	mitWasser := data.Wasser != nil && invoiceType != "strom"
	mitStrom := data.Strom != nil && invoiceType != "wasser"
	switch {
	case mitWasser && mitStrom:
		w, s := data.Wasser.Paechter, data.Strom.Paechter
		if (w == nil) != (s == nil) || w != nil && (w.Name != s.Name || w.Adresse != s.Adresse) {
			return nil, ErrVerschiedenePaechter
		}
		data.Paechter = w
	case mitWasser:
		data.Paechter = data.Wasser.Paechter
	case mitStrom:
		data.Paechter = data.Strom.Paechter
	}

	return data, nil
}

func GenerateInfoPDF(parzelle *models.Parzelle, org *models.OrganizationSettings, subject, message string) ([]byte, error) {
	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := PDFTranslator(pdf)
	pdf.AddPage()

	pdf.SetFont("Arial", "B", 16)
	pdf.Cell(190, 10, tr(subject))
	pdf.Ln(12)

	pdf.SetFont("Arial", "", 11)
	if org != nil && org.Name != "" {
		pdf.Cell(190, 6, tr(org.Name))
		pdf.Ln(6)
	}
	pdf.Cell(190, 6, tr(fmt.Sprintf("Parzelle: %s", parzelle.Nummer)))
	pdf.Ln(6)
	pdf.Cell(190, 6, tr(fmt.Sprintf("Pächter: %s", parzelle.PaechterName)))
	pdf.Ln(10)
	pdf.MultiCell(190, 6, tr(message), "", "", false)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// invoiceNumber leitet die Rechnungsnummer aus Parzelle, Jahr, Monat und Typ ab.
// Ein erneuter Abruf derselben Rechnung ergibt dadurch dieselbe Nummer.
func invoiceNumber(data *InvoiceDocumentData) string {
	typ := map[string]string{"wasser": "W", "strom": "S", "both": "WS"}[data.Type]
	return fmt.Sprintf("%s-%04d-%02d-%s", strings.TrimSpace(data.Parzelle.Nummer), data.Year, data.Month, typ)
}

func GenerateInvoicePDF(data *InvoiceDocumentData) ([]byte, error) {
	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := PDFTranslator(pdf)
	pdf.AddPage()

	// Zeilen brechen am Seitenrand um und entfallen, wenn der Wert nicht gepflegt ist.
	zeile := func(label, wert string) {
		if wert = strings.TrimSpace(wert); wert != "" {
			pdf.MultiCell(190, 6, tr(label+wert), "", "L", false)
		}
	}
	// Tabelle und Zahlungsblock sollen nicht über den Seitenumbruch zerfallen.
	zusammenhalten := func(hoehe float64) {
		_, seitenhoehe := pdf.GetPageSize()
		_, _, _, unten := pdf.GetMargins()
		if pdf.GetY()+hoehe > seitenhoehe-unten {
			pdf.AddPage()
		}
	}

	pdf.SetFont("Arial", "B", 16)
	pdf.Cell(190, 10, tr("Rechnung"))
	pdf.Ln(12)

	pdf.SetFont("Arial", "", 11)
	org := data.Org
	if org == nil {
		org = &models.OrganizationSettings{}
	}
	zeile("", org.Name)
	zeile("", formatAddress(org.Strasse, org.Hausnummer, org.PLZ, org.Ort))
	zeile("Steuernummer: ", org.Steuernummer)
	zeile("Registernummer: ", org.Registernummer)
	pdf.Ln(4)

	zeile("Rechnungsnummer: ", invoiceNumber(data))
	zeile("Ausstellungsdatum: ", data.Generated.Format("02.01.2006"))
	zeile("Zeitraum: ", fmt.Sprintf("%02d/%d", data.Month, data.Year))
	pdf.Ln(4)

	zeile("Parzelle: ", data.Parzelle.Nummer)
	zeile("", data.Paechter.Zeile())
	if data.Paechter != nil {
		zeile("Rechnungsadresse: ", data.Paechter.Adresse)
	}
	pdf.Ln(6)

	zusammenhalten(4 * 8)
	pdf.SetFont("Arial", "B", 12)
	pdf.CellFormat(90, 8, tr("Position"), "1", 0, "", false, 0, "")
	pdf.CellFormat(40, 8, tr("Verbrauch"), "1", 0, "", false, 0, "")
	pdf.CellFormat(40, 8, tr("Kosten"), "1", 1, "", false, 0, "")

	pdf.SetFont("Arial", "", 11)
	total := 0.0
	if (data.Type == "wasser" || data.Type == "both") && data.Wasser != nil {
		pdf.CellFormat(90, 8, tr("Wasser"), "1", 0, "", false, 0, "")
		pdf.CellFormat(40, 8, tr(fmt.Sprintf("%.2f m³", data.Wasser.Verbrauch)), "1", 0, "", false, 0, "")
		pdf.CellFormat(40, 8, tr(fmt.Sprintf("%.2f €", data.Wasser.Kosten)), "1", 1, "", false, 0, "")
		total += data.Wasser.Kosten
	}
	if (data.Type == "strom" || data.Type == "both") && data.Strom != nil {
		pdf.CellFormat(90, 8, tr("Strom"), "1", 0, "", false, 0, "")
		pdf.CellFormat(40, 8, tr(fmt.Sprintf("%.2f kWh", data.Strom.Verbrauch)), "1", 0, "", false, 0, "")
		pdf.CellFormat(40, 8, tr(fmt.Sprintf("%.2f €", data.Strom.Kosten)), "1", 1, "", false, 0, "")
		total += data.Strom.Kosten
	}

	pdf.SetFont("Arial", "B", 12)
	pdf.CellFormat(130, 8, tr("Gesamt"), "1", 0, "R", false, 0, "")
	pdf.CellFormat(40, 8, tr(fmt.Sprintf("%.2f €", total)), "1", 1, "", false, 0, "")

	if strings.TrimSpace(org.Kontoinhaber+org.IBAN+org.BIC) != "" {
		pdf.SetFont("Arial", "", 11)
		inhaber := pdf.SplitLines([]byte(tr("Kontoinhaber: "+org.Kontoinhaber)), 190)
		pdf.Ln(8)
		zusammenhalten(8 + float64(len(inhaber)+3)*6)

		pdf.SetFont("Arial", "B", 12)
		pdf.Cell(190, 8, tr("Zahlung per Überweisung"))
		pdf.Ln(8)
		pdf.SetFont("Arial", "", 11)
		zeile("Kontoinhaber: ", org.Kontoinhaber)
		zeile("IBAN: ", org.IBAN)
		zeile("BIC: ", org.BIC)
		zeile("Verwendungszweck: ", "Rechnung "+invoiceNumber(data))
	}

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func GenerateInspektionPDFBytes(id int) ([]byte, error) {
	inspektion, err := models.GetInspektionByID(id)
	if err != nil {
		return nil, err
	}

	parzelle, err := models.GetParzelleByID(inspektion.ParzelleID)
	if err != nil {
		return nil, err
	}

	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := PDFTranslator(pdf)
	pdf.AddPage()
	pdf.SetFont("Arial", "B", 16)
	pdf.Cell(190, 10, tr("Inspektionsprotokoll"))
	pdf.Ln(8)
	pdf.SetFont("Arial", "I", 9)
	pdf.Cell(190, 6, tr("Nach den Hamburger Richtlinien — Landesbund der Gartenfreunde in Hamburg e.V."))
	pdf.Ln(10)
	pdf.SetFont("Arial", "", 11)
	pdf.Cell(190, 6, tr(fmt.Sprintf("Parzelle: %s", parzelle.Nummer)))
	pdf.Ln(6)
	pdf.Cell(190, 6, tr(inspektion.Paechter.Zeile()))
	pdf.Ln(6)
	pdf.Cell(190, 6, tr(fmt.Sprintf("Datum: %s", inspektion.Datum.Format("02.01.2006"))))
	pdf.Ln(10)
	for _, mangel := range inspektion.Maengel {
		pdf.MultiCell(190, 6, tr(fmt.Sprintf("%d. %s", mangel.Nr, mangel.Beschreibung)), "", "", false)
	}
	if inspektion.WeitereAuflagen != "" {
		pdf.MultiCell(190, 6, tr("Weitere Auflagen/Hinweise: "+inspektion.WeitereAuflagen), "", "L", false)
	}
	pdf.MultiCell(190, 6, tr(inspektion.ToilettenText()), "", "L", false)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func GenerateWertermittlungPDFBytes(id int) ([]byte, error) {
	wertermittlung, err := models.GetWertermittlungByID(id)
	if err != nil {
		return nil, err
	}

	parzelle, err := models.GetParzelleByID(wertermittlung.ParzelleID)
	if err != nil {
		return nil, err
	}

	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := PDFTranslator(pdf)
	pdf.AddPage()
	pdf.SetFont("Arial", "B", 16)
	pdf.Cell(190, 10, tr("Wertermittlungsprotokoll"))
	pdf.Ln(8)
	pdf.SetFont("Arial", "I", 9)
	pdf.Cell(190, 6, tr("Nach den Hamburger Richtlinien — Landesbund der Gartenfreunde in Hamburg e.V."))
	pdf.Ln(10)
	pdf.SetFont("Arial", "", 11)
	pdf.Cell(190, 6, tr(fmt.Sprintf("Parzelle: %s", parzelle.Nummer)))
	pdf.Ln(6)
	pdf.Cell(190, 6, tr(wertermittlung.Paechter.Zeile()))
	pdf.Ln(6)
	pdf.Cell(190, 6, tr(fmt.Sprintf("Datum: %s", wertermittlung.Datum.Format("02.01.2006"))))
	pdf.Ln(10)
	addLine := func(label string, value float64) {
		pdf.CellFormat(80, 8, tr(label), "1", 0, "", false, 0, "")
		pdf.CellFormat(50, 8, tr(fmt.Sprintf("%.2f €", value)), "1", 1, "", false, 0, "")
	}
	addLine("Laube", wertermittlung.LaubeWert)
	addLine("Baulichkeiten", wertermittlung.BaulichkeitenWert)
	addLine("Obstgehölze", wertermittlung.ObstWert)
	addLine("Gemüse/Kräuter", wertermittlung.GemuseWert)
	addLine("Ziergehölze", wertermittlung.ZierWert)
	addLine("Gesamt", wertermittlung.GesamtWert)
	pdf.Ln(4)
	for _, hinweis := range wertermittlung.Details.Voraussetzungen {
		pdf.MultiCell(190, 6, tr("Fehlende Voraussetzung - "+hinweis), "", "L", false)
	}
	for _, hinweis := range wertermittlung.Details.Hinweise {
		pdf.MultiCell(190, 6, tr("Abweichung vom Richtwert - "+hinweis), "", "L", false)
	}
	pdf.Ln(4)
	pdf.MultiCell(190, 6, tr(WertermittlungHinweisText), "", "", false)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func formatAddress(strasse, hausnr, plz, ort string) string {
	parts := make([]string, 0, 2)
	for _, line := range []string{strasse + " " + hausnr, plz + " " + ort} {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, ", ")
}
