package services

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/models"

	"github.com/jung-kurt/gofpdf"
)

var (
	pdfStream = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
	pdfText   = regexp.MustCompile(`(?s)\(((?:\\.|[^\\)])*)\) ?Tj`)
)

// pdfSeiten liefert den Text jeder Seite, eine Ausgabezeile je Textbefehl.
func pdfSeiten(t *testing.T, data []byte) []string {
	t.Helper()
	var seiten []string
	for _, stream := range pdfStream.FindAllSubmatch(data, -1) {
		reader, err := zlib.NewReader(bytes.NewReader(stream[1]))
		if err != nil {
			continue
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		var seite strings.Builder
		for _, text := range pdfText.FindAllSubmatch(content, -1) {
			for i := 0; i < len(text[1]); i++ {
				b := text[1][i]
				if b == '\\' {
					i++
					b = text[1][i]
				}
				if b == 0x80 {
					seite.WriteRune('€')
				} else {
					seite.WriteRune(rune(b)) // Latin-1 genügt für die Testtexte
				}
			}
			seite.WriteByte('\n')
		}
		seiten = append(seiten, seite.String())
	}
	if len(seiten) == 0 {
		t.Fatal("kein Text im PDF gefunden")
	}
	return seiten
}

func rechnungsdaten() *InvoiceDocumentData {
	return &InvoiceDocumentData{
		Parzelle: &models.Parzelle{Nummer: "12a", PaechterName: "Heutiger Pächter", PaechterStrasse: "Neuer Weg"},
		Paechter: &models.PaechterStand{Name: "Jürgen Yıldırım", Adresse: "Am Weg 3, 22301 Hamburg"},
		Org: &models.OrganizationSettings{Name: "KGV Abendruh e.V.", Strasse: "Gartenweg", Hausnummer: "7", PLZ: "22305", Ort: "Hamburg",
			IBAN: "DE02 1203 0000 0000 2020 51", BIC: "BYLADEM1001", Kontoinhaber: "KGV Abendruh", Steuernummer: "17/123/45678", Registernummer: "VR 1234"},
		Month: 3, Year: 2026, Type: "both",
		Wasser:    &models.Wasser{Verbrauch: 4.5, Kosten: 12.3},
		Strom:     &models.Strom{Verbrauch: 80, Kosten: 31.2},
		Generated: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC),
	}
}

func rechnungsseiten(t *testing.T, data *InvoiceDocumentData) []string {
	t.Helper()
	pdf, err := GenerateInvoicePDF(data)
	if err != nil {
		t.Fatal(err)
	}
	return pdfSeiten(t, pdf)
}

func TestRechnungEnthaeltAngabenZurZahlung(t *testing.T) {
	seiten := rechnungsseiten(t, rechnungsdaten())
	if len(seiten) != 1 {
		t.Errorf("%d Seiten", len(seiten))
	}
	for _, want := range []string{
		"KGV Abendruh e.V.\n", "Gartenweg 7, 22305 Hamburg\n", "Steuernummer: 17/123/45678\n", "Registernummer: VR 1234\n",
		"Rechnungsnummer: 12a-2026-03-WS\n", "Ausstellungsdatum: 02.04.2026\n", "Zeitraum: 03/2026\n",
		"Pächter: Jürgen Yildirim\n", "Rechnungsadresse: Am Weg 3, 22301 Hamburg\n", "43.50 €\n",
		"Kontoinhaber: KGV Abendruh\n", "IBAN: DE02 1203 0000 0000 2020 51\n", "BIC: BYLADEM1001\n",
		"Verwendungszweck: Rechnung 12a-2026-03-WS\n",
	} {
		if !strings.Contains(seiten[0], want) {
			t.Errorf("%q fehlt in:\n%s", want, seiten[0])
		}
	}

	wasser := rechnungsdaten()
	wasser.Type = "wasser"
	if text := rechnungsseiten(t, wasser)[0]; !strings.Contains(text, "Rechnungsnummer: 12a-2026-03-W\n") {
		t.Errorf("Rechnungsnummer unterscheidet den Typ nicht:\n%s", text)
	}
}

// Nicht gepflegte Angaben entfallen samt Beschriftung.
func TestRechnungOhneGepflegteVereinsdaten(t *testing.T) {
	data := rechnungsdaten()
	data.Org = &models.OrganizationSettings{Name: "KGV Abendruh e.V."}
	text := rechnungsseiten(t, data)[0]
	for _, label := range []string{"Steuernummer", "Registernummer", "IBAN", "BIC", "Kontoinhaber", "Verwendungszweck", "Zahlung"} {
		if strings.Contains(text, label) {
			t.Errorf("%q ohne gepflegten Wert gedruckt:\n%s", label, text)
		}
	}

	data.Org.IBAN = "DE02"
	text = rechnungsseiten(t, data)[0]
	if !strings.Contains(text, "IBAN: DE02\n") || !strings.Contains(text, "Verwendungszweck") || strings.Contains(text, "BIC") {
		t.Errorf("Zahlungsblock nur mit IBAN:\n%s", text)
	}
}

// Tabelle und Zahlungsblock bleiben an jeder Umbruchstelle zusammen, und lange
// Texte gehen nicht am Seitenrand verloren.
func TestRechnungUmbruch(t *testing.T) {
	zweiseitig := 0
	for zeilen := 1; zeilen < 45; zeilen++ {
		data := rechnungsdaten()
		data.Org.Name = strings.TrimSpace(strings.Repeat("Vereinsname\n", zeilen))
		seiten := rechnungsseiten(t, data)
		if len(seiten) > 1 {
			zweiseitig++
		}
		if n := strings.Count(strings.Join(seiten, ""), "Vereinsname\n"); n != zeilen {
			t.Fatalf("%d von %d Zeilen gedruckt", n, zeilen)
		}
		for i, seite := range seiten {
			for _, block := range [][2]string{{"Position\n", "Gesamt\n"}, {"Zahlung per", "Verwendungszweck"}} {
				if strings.Contains(seite, block[0]) != strings.Contains(seite, block[1]) {
					t.Errorf("%d Zeilen: Block %q ist auf Seite %d zerrissen", zeilen, block[0], i+1)
				}
			}
		}
	}
	if zweiseitig == 0 {
		t.Error("kein Umbruch geprüft")
	}

	data := rechnungsdaten()
	data.Org.Name = strings.Repeat("Kleingartenverein ", 12) + "Schluss"
	if text := rechnungsseiten(t, data)[0]; !strings.Contains(text, "Schluss\n") || strings.Contains(text, strings.Repeat("Kleingartenverein ", 7)) {
		t.Errorf("langer Vereinsname bricht nicht um:\n%s", text)
	}
}

func TestPDFTranslator(t *testing.T) {
	tr := PDFTranslator(gofpdf.New("P", "mm", "A4", ""))
	latin1 := func(s string) string { // erwartete CP1252-Bytes der Umlaute
		var b strings.Builder
		for _, r := range s {
			b.WriteByte(byte(r))
		}
		return b.String()
	}
	for in, want := range map[string]string{
		"Müller & Söhne, Straße 1.": latin1("Müller & Söhne, Straße 1."),
		"5,00 € für 3 m³":           "5,00 \x80 f\xfcr 3 m\xb3",
		"Yıldırım":                  "Yildirim",
		"Łukasz Wiśniewski":         "Lukasz Wisniewski",
		"Đorđević, Ștefănescu":      "Dordevic, Stefanescu",
		"Dvořák, Kőműves":           latin1("Dvorák, Komuves"),
		"Nguyễn Thị Ánh":            latin1("Nguyen Thi Ánh"),
		"Оксана Шевченко":           "Oksana Shevchenko",
		"Ju\u0308rgen Rene\u0301":   latin1("Jürgen Rene"),
		"🌻 田":                       "? ?",
	} {
		if got := tr(in); got != want {
			t.Errorf("%q -> %q, erwartet %q", in, got, want)
		}
	}
}
