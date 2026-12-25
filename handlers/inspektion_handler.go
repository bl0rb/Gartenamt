package handlers

import (
	"fmt"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/jung-kurt/gofpdf"
)

// mangelView spiegelt models.Mangel für die Formularanzeige, ergänzt um
// Checked (in diesem Submit angehakt) - so verwenden GET- und Fehler-Rerender
// denselben Typ und das Template kann {{.Checked}} gefahrlos auf beiden Wegen
// auswerten.
type mangelView struct {
	Nr              int
	Beschreibung    string
	Rechtsgrundlage string
	Erfuellt        bool
	Checked         bool
}

// buildMangelViews liefert die vordefinierten Mängel fürs Formular. checkedNrs
// markiert die im aktuellen (fehlgeschlagenen) Submit angehakten Positionen,
// damit sie beim Rerender erhalten bleiben; bei nil (GET) ist keine Position
// angehakt.
func buildMangelViews(checkedNrs map[int]bool) []mangelView {
	views := make([]mangelView, 0, len(models.VordefinierteManagel))
	for _, vm := range models.VordefinierteManagel {
		views = append(views, mangelView{
			Nr:              vm.Nr,
			Beschreibung:    vm.Beschreibung,
			Rechtsgrundlage: vm.Rechtsgrundlage,
			Erfuellt:        vm.Erfuellt,
			Checked:         checkedNrs[vm.Nr],
		})
	}
	return views
}

// checkedMangelNrs liest die im Request angehakten Mängel-Nummern. Für bereits
// erfüllte (disabled) Positionen liefert das Template zusätzlich ein
// hidden-Feld mit demselben Namen - der Browser überträgt disabled-Checkboxen
// sonst gar nicht.
func checkedMangelNrs(r *http.Request) map[int]bool {
	checked := make(map[int]bool)
	for _, vm := range models.VordefinierteManagel {
		if r.FormValue(fmt.Sprintf("mangel_%d", vm.Nr)) == "true" {
			checked[vm.Nr] = true
		}
	}
	return checked
}

// renderInspektionForm rendert das Inspektionsformular erneut - mit Fehlermeldung
// und allen bereits eingegebenen Werten (angehakte Mängel, Frist, Freitext),
// statt sie bei einem Speicherfehler zu verwerfen.
func renderInspektionForm(w http.ResponseWriter, r *http.Request, parzelle *models.Parzelle, errMsg string) {
	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/inspektion.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":                "Inspektion - Parzelle " + parzelle.Nummer,
		"Parzelle":             parzelle,
		"Inspektion":           nil,
		"VordefinierteManagel": buildMangelViews(checkedMangelNrs(r)),
		"Error":                errMsg,
		"Today":                time.Now().Format("2006-01-02"),
		"WeitereAuflagen":      r.FormValue("weitere_auflagen"),
		"FristValue":           r.FormValue("frist"),
		"KeineToiletten":       r.FormValue("keine_toiletten") == "true",
		"AuflagenErfuellt":     r.FormValue("auflagen_erfuellt") == "true",
		"ParzellenBasePath":    parzellenBasePath(r),
	}))
}

// inspektionPruefen liefert die Meldung zur verletzten Regel oder "". Dieselbe
// Regel prüft das Skript in templates/inspektion.html vor dem Absenden.
func inspektionPruefen(i *models.Inspektion) string {
	hatAuflagen := len(i.Maengel) > 0 || i.WeitereAuflagen != ""
	switch {
	case !i.AuflagenErfuellt && !hatAuflagen:
		return "Bitte wählen Sie entweder \"einwandfreier Zustand\" oder mindestens einen Mangel aus, oder tragen Sie weitere Auflagen ein."
	case i.AuflagenErfuellt && hatAuflagen:
		return "Ein einwandfreier Zustand schließt Mängel und weitere Auflagen aus."
	case len(i.Maengel) > 0 && i.Frist == nil:
		return "Bei festgestellten Mängeln ist eine Frist zur Mängelbeseitigung erforderlich."
	}
	return ""
}

// aktuelleInspektion liefert die jüngste Inspektion des laufenden
// Pachtverhältnisses, nil wenn es keine gibt.
func aktuelleInspektion(parzelle *models.Parzelle) (*models.Inspektion, error) {
	inspektion, err := models.GetInspektionByParzelleID(parzelle.ID)
	if err != nil {
		return nil, lesefehler(err)
	}
	if !parzelle.BetrifftHeutigenPaechter(inspektion.Datum) {
		return nil, nil
	}
	return inspektion, nil
}

func InspektionHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	parzelleID, err := strconv.Atoi(vars["parzelle_id"])
	if err != nil {
		// Eigentümer-Entscheidung 26.08.2026: Die Inspektion startet immer aus
		// dem Kontext einer Parzelle (Route /inspektion/{parzelle_id}) - es gibt
		// keine eigenständige Parzellen-Auswahl mehr auf dieser Seite. Eine
		// fehlende oder unlesbare ID hat hier keinen sinnvollen Kontext mehr,
		// daher direkt zurück zur Parzellenliste statt einer Fehlerseite.
		http.Redirect(w, r, parzellenBasePath(r), http.StatusSeeOther)
		return
	}

	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	if r.Method == "POST" {
		inspektion := &models.Inspektion{
			ParzelleID:       parzelleID,
			Datum:            time.Now(),
			AuflagenErfuellt: r.FormValue("auflagen_erfuellt") == "true",
			WeitereAuflagen:  strings.TrimSpace(r.FormValue("weitere_auflagen")),
			KeineToiletten:   r.FormValue("keine_toiletten") == "true",
		}

		if frist := r.FormValue("frist"); frist != "" {
			t, err := time.Parse("2006-01-02", frist)
			if err != nil {
				renderInspektionForm(w, r, parzelle, "Die Frist zur Mängelbeseitigung ist kein gültiges Datum.")
				return
			}
			inspektion.Frist = &t
		}

		var maengel []models.Mangel
		for _, vm := range models.VordefinierteManagel {
			if r.FormValue(fmt.Sprintf("mangel_%d", vm.Nr)) == "true" {
				maengel = append(maengel, vm)
			}
		}

		inspektion.Maengel = maengel

		if meldung := inspektionPruefen(inspektion); meldung != "" {
			renderInspektionForm(w, r, parzelle, meldung)
			return
		}

		if err := inspektion.Save(); err != nil {
			log.Printf("ERROR: Inspektion der Parzelle %d: %v", parzelleID, err)
			renderInspektionForm(w, r, parzelle, "Die Inspektion konnte nicht gespeichert werden. Bitte versuchen Sie es erneut.")
			return
		}

		http.Redirect(w, r, parzellenBasePath(r)+"/"+strconv.Itoa(parzelleID), http.StatusSeeOther)
		return
	}

	inspektion, err := aktuelleInspektion(parzelle)
	if err != nil {
		renderLadefehler(w, r, err, "")
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/inspektion.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":                "Inspektion - Parzelle " + parzelle.Nummer,
		"Parzelle":             parzelle,
		"Inspektion":           inspektion,
		"VordefinierteManagel": buildMangelViews(nil),
		"Today":                time.Now().Format("2006-01-02"),
		"ParzellenBasePath":    parzellenBasePath(r),
	}))
}

// pdfPaechter druckt die Zeile zum Pächter in den Stammdatenblock der
// Protokolle. Die Schrift steht auf der fetten Beschriftung.
func pdfPaechter(pdf *gofpdf.Fpdf, tr func(string) string, paechter *models.PaechterStand) {
	if paechter == nil {
		pdf.Cell(87, 5, tr(models.PaechterNichtErfasst))
		return
	}
	pdf.Cell(22, 5, tr("Pächter:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(65, 5, tr(paechter.Name))
}

func generateInspektionPDF(w http.ResponseWriter, r *http.Request, id int) {
	inspektion, err := models.GetInspektionByID(id)
	if err != nil {
		// Gestylte Fehlerseite wie beim Wertermittlungs-Pendant — ein
		// veralteter Protokoll-Link fällt sonst aus dem Layout.
		renderLadefehler(w, r, err, "Diese Inspektion wurde nicht gefunden.")
		return
	}

	parzelle, err := models.GetParzelleByID(inspektion.ParzelleID)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := services.PDFTranslator(pdf)

	// Footer
	pdf.SetFooterFunc(func() {
		pdf.SetY(-15)
		pdf.SetFont("Arial", "I", 8)
		pdf.SetTextColor(120, 120, 120)
		pdf.CellFormat(0, 5, tr(fmt.Sprintf("%s   |   Seite %d", lghOrgName, pdf.PageNo())), "", 0, "C", false, 0, "")
	})

	pdf.AddPage()

	pageW := 190.0
	leftX := 10.0

	// ── Header-Balken ──────────────────────────────────────────────
	pdf.SetFillColor(35, 84, 133)
	pdf.Rect(leftX, 10, pageW, 18, "F")
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 16)
	pdf.SetXY(leftX+2, 13)
	pdf.Cell(130, 9, tr("Inspektionsprotokoll"))
	pdf.SetFont("Arial", "", 10)
	pdf.SetXY(leftX+130, 14)
	pdf.Cell(58, 7, tr(inspektion.Datum.Format("02.01.2006")))
	pdf.SetXY(leftX+2, 22)
	pdf.SetFont("Arial", "", 8)
	pdf.Cell(pageW-4, 5, tr(lghOrgName+" — Inspektion nach den Hamburger Richtlinien"))

	// ── Stammdaten-Block ────────────────────────────────────────────
	pdf.SetFillColor(240, 244, 248)
	pdf.SetDrawColor(180, 195, 210)
	blockH := 20.0
	if inspektion.Frist != nil {
		blockH = 26.0
	}
	pdf.Rect(leftX, 32, pageW, blockH, "FD")
	pdf.SetTextColor(35, 35, 35)

	// Linke Spalte
	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+3, 35)
	pdf.Cell(22, 5, tr("Verein:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(65, 5, tr(parzelle.Verein))

	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+3, 41)
	pdf.Cell(22, 5, tr("Parzelle:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(65, 5, tr(parzelle.Nummer))

	if inspektion.Frist != nil {
		pdf.SetFont("Arial", "B", 9)
		pdf.SetXY(leftX+3, 47)
		pdfPaechter(pdf, tr, inspektion.Paechter)
	}

	// Rechte Spalte
	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+97, 35)
	pdf.Cell(22, 5, tr("Datum:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(70, 5, tr(inspektion.Datum.Format("02.01.2006")))

	if inspektion.Frist != nil {
		pdf.SetFont("Arial", "B", 9)
		pdf.SetXY(leftX+97, 41)
		pdf.Cell(22, 5, tr("Frist bis:"))
		pdf.SetFont("Arial", "", 9)
		pdf.Cell(70, 5, tr(inspektion.Frist.Format("02.01.2006")))
	}

	if inspektion.Frist == nil {
		pdf.SetFont("Arial", "B", 9)
		pdf.SetXY(leftX+3, 47)
		pdfPaechter(pdf, tr, inspektion.Paechter)
	}

	// ── Mängelliste ─────────────────────────────────────────────────
	startY := 32 + blockH + 6
	pdf.SetXY(leftX, startY)
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(35, 84, 133)
	pdf.Cell(pageW, 6, tr("Festgestellte Mängel"))
	pdf.SetDrawColor(35, 84, 133)
	lineY := startY + 7
	pdf.Line(leftX, lineY, leftX+pageW, lineY)
	pdf.SetDrawColor(180, 195, 210)
	pdf.SetXY(leftX, lineY+2)

	// Tabellenkopf
	pdf.SetFillColor(35, 84, 133)
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 9)
	pdf.CellFormat(10, 7, tr("Nr."), "1", 0, "C", true, 0, "")
	pdf.CellFormat(8, 7, "", "1", 0, "C", true, 0, "")
	pdf.CellFormat(112, 7, tr("Beschreibung"), "1", 0, "L", true, 0, "")
	pdf.CellFormat(60, 7, tr("Rechtsgrundlage"), "1", 1, "L", true, 0, "")

	isMaengelSelected := func(nr int) bool {
		for _, m := range inspektion.Maengel {
			if m.Nr == nr {
				return true
			}
		}
		return false
	}

	pdf.SetTextColor(35, 35, 35)
	pdf.SetFont("Arial", "", 9)

	for i, mangel := range models.VordefinierteManagel {
		rowY := pdf.GetY()

		// Seitenumbruch-Prüfung
		if rowY > 260 {
			pdf.AddPage()
			rowY = pdf.GetY()
		}

		// Zeilenfarbe abwechselnd
		if i%2 == 0 {
			pdf.SetFillColor(255, 255, 255)
		} else {
			pdf.SetFillColor(235, 244, 253)
		}

		// Höhe der Beschreibungszelle berechnen (MultiCell)
		lineCount := pdf.SplitLines([]byte(tr(mangel.Beschreibung)), 112)
		cellH := float64(len(lineCount)) * 5.5
		if cellH < 6 {
			cellH = 6
		}

		// Nummer
		pdf.CellFormat(10, cellH, fmt.Sprintf("%d", mangel.Nr), "1", 0, "C", true, 0, "")

		// Checkbox
		chkX := pdf.GetX()
		pdf.CellFormat(8, cellH, "", "1", 0, "C", true, 0, "")
		if isMaengelSelected(mangel.Nr) {
			pdf.SetXY(chkX, rowY+(cellH-5)/2)
			pdf.SetFont("Arial", "B", 10)
			pdf.Cell(8, 5, "X")
			pdf.SetFont("Arial", "", 9)
			pdf.SetXY(chkX+8, rowY)
		}

		// Beschreibung
		descX := pdf.GetX()
		pdf.MultiCell(112, 5.5, tr(mangel.Beschreibung), "1", "L", true)
		newY := pdf.GetY()

		// Rechtsgrundlage
		pdf.SetXY(descX+112, rowY)
		pdf.CellFormat(60, newY-rowY, tr(mangel.Rechtsgrundlage), "1", 0, "L", true, 0, "")
		pdf.SetXY(leftX, newY)
	}

	// ── Weitere Auflagen ───────────────────────────────────────────
	if inspektion.WeitereAuflagen != "" {
		pdf.Ln(5)
		if pdf.GetY() > 245 {
			pdf.AddPage()
		}
		pdf.SetFont("Arial", "B", 11)
		pdf.SetTextColor(35, 84, 133)
		pdf.Cell(pageW, 6, tr("Weitere Auflagen/Hinweise"))
		pdf.Ln(8)
		pdf.SetFont("Arial", "", 10)
		pdf.SetTextColor(35, 35, 35)
		pdf.MultiCell(pageW, 5.5, tr(inspektion.WeitereAuflagen), "1", "L", false)
	}

	// ── Auflagen-Status ────────────────────────────────────────────
	pdf.Ln(5)
	if pdf.GetY() > 245 {
		pdf.AddPage()
	}
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(35, 84, 133)
	pdf.Cell(pageW, 6, tr("Status der Auflagen"))
	auflagenLineY := pdf.GetY() + 7
	pdf.SetDrawColor(35, 84, 133)
	pdf.Line(leftX, auflagenLineY, leftX+pageW, auflagenLineY)
	pdf.SetDrawColor(180, 195, 210)
	pdf.Ln(9)

	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(35, 35, 35)

	// Checkbox Auflagen erfüllt
	chkX := pdf.GetX()
	pdf.SetFillColor(255, 255, 255)
	pdf.CellFormat(7, 7, "", "1", 0, "C", true, 0, "")
	if inspektion.AuflagenErfuellt {
		pdf.SetXY(chkX, pdf.GetY())
		pdf.SetFont("Arial", "B", 10)
		pdf.Cell(7, 7, "X")
		pdf.SetFont("Arial", "", 10)
	}
	pdf.SetXY(chkX+8, pdf.GetY())
	pdf.Cell(pageW-8, 7, tr(" Alle Auflagen erfüllt"))
	pdf.Ln(8)

	// Checkbox Auflagen nicht erfüllt
	chkX = pdf.GetX()
	pdf.CellFormat(7, 7, "", "1", 0, "C", true, 0, "")
	if !inspektion.AuflagenErfuellt {
		pdf.SetXY(chkX, pdf.GetY())
		pdf.SetFont("Arial", "B", 10)
		pdf.Cell(7, 7, "X")
		pdf.SetFont("Arial", "", 10)
	}
	pdf.SetXY(chkX+8, pdf.GetY())
	pdf.Cell(pageW-8, 7, tr(" Auflagen nicht erfüllt"))
	pdf.Ln(8)
	pdf.MultiCell(pageW, 6, tr(inspektion.ToilettenText()), "", "L", false)

	// ── Unterschriften-Block ───────────────────────────────────────
	if pdf.GetY() > 240 {
		pdf.AddPage()
	}
	pdf.Ln(10)
	signY := pdf.GetY()
	pdf.SetDrawColor(80, 80, 80)
	pdf.Line(leftX+5, signY, leftX+80, signY)
	pdf.Line(leftX+105, signY, leftX+180, signY)
	pdf.SetFont("Arial", "", 9)
	pdf.SetTextColor(80, 80, 80)
	pdf.SetXY(leftX+5, signY+2)
	pdf.Cell(75, 5, tr("Unterschrift Vereinsvertreter"))
	pdf.SetXY(leftX+105, signY+2)
	pdf.Cell(75, 5, tr("Unterschrift Pächter"))

	// ── Ausgabe ────────────────────────────────────────────────────
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=inspektion_%s_%s.pdf",
			sanitizeFilePart(parzelle.Nummer), inspektion.Datum.Format("2006-01-02")))

	if err = pdf.Output(w); err != nil {
		// Bewusst http.Error: die Content-Disposition-/PDF-Header sind zu
		// diesem Zeitpunkt bereits gesendet, eine gerenderte HTML-Fehlerseite
		// wäre hier nicht mehr sauber möglich (identisch zum
		// Wertermittlungs-PDF-Pfad).
		http.Error(w, "Fehler beim Generieren des PDFs", http.StatusInternalServerError)
		return
	}
}
