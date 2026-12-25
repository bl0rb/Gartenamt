package handlers

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

// gespeichert sind die Beträge und Einzelangaben der jüngsten Wertermittlung
// einer Parzelle, wie sie in der Datenbank stehen.
type gespeichert struct {
	id                                                int
	laube, baulichkeiten, obst, gemuese, zier, gesamt float64
	details                                           string
}

func ladeGespeichert(t *testing.T, parzelleID int) gespeichert {
	t.Helper()
	var g gespeichert
	if err := models.DB.QueryRow(`SELECT id, laube_wert, baulichkeiten_wert, obst_wert, gemuese_wert, zier_wert, gesamt_wert, details
		FROM wertermittlungen WHERE parzelle_id = ? ORDER BY id DESC LIMIT 1`, parzelleID).
		Scan(&g.id, &g.laube, &g.baulichkeiten, &g.obst, &g.gemuese, &g.zier, &g.gesamt, &g.details); err != nil {
		t.Fatalf("gespeicherte Wertermittlung: %v", err)
	}
	return g
}

func (g gespeichert) hinweise(t *testing.T) []string {
	t.Helper()
	var d struct {
		Hinweise []string `json:"hinweise"`
	}
	if err := json.Unmarshal([]byte(g.details), &d); err != nil {
		t.Fatal(err)
	}
	return d.Hinweise
}

func fast(a, b float64) bool { return math.Abs(a-b) < 0.005 }

// eingabefeld liefert das Markup eines Formularfelds, bei Auswahlfeldern samt Optionen.
func eingabefeld(t *testing.T, body, id string) string {
	t.Helper()
	feld := regexp.MustCompile(`(?s)<(?:input|textarea|select)\b[^>]*\bid="` + id + `"[^>]*>(?:\s*<option.*?</select>)?`).FindString(body)
	if feld == "" {
		t.Fatalf("Feld %s fehlt auf der Seite", id)
	}
	return feld
}

var pdfStrom = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
var pdfTextstueck = regexp.MustCompile(`(?s)\(((?:\\.|[^\\)])*)\)\s*Tj`)

// pdfSeiten entpackt die Seiteninhalte einer PDF-Datei und liefert je Seite den
// gedruckten Text mit einem Leerzeichen zwischen den Textstücken.
func pdfSeiten(t *testing.T, pdf []byte) []string {
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("kein PDF: %.200s", pdf)
	}
	var seiten []string
	for _, m := range pdfStrom.FindAllSubmatch(pdf, -1) {
		z, err := zlib.NewReader(bytes.NewReader(m[1]))
		if err != nil {
			continue
		}
		inhalt, err := io.ReadAll(z)
		if err != nil || !bytes.Contains(inhalt, []byte("Tj")) {
			continue
		}
		var text []string
		for _, s := range pdfTextstueck.FindAllSubmatch(inhalt, -1) {
			var sb strings.Builder
			for _, b := range bytes.ReplaceAll(s[1], []byte(`\`), nil) {
				if b == 0x80 {
					sb.WriteRune('€')
				} else {
					sb.WriteRune(rune(b))
				}
			}
			text = append(text, strings.TrimSpace(sb.String()))
		}
		seiten = append(seiten, strings.Join(text, " "))
	}
	return seiten
}

func protokollPDF(t *testing.T, typ string, id int) *httptest.ResponseRecorder {
	t.Helper()
	req := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/protokoll/"+typ, nil),
		map[string]string{"typ": typ, "id": fmt.Sprint(id)})
	rec := httptest.NewRecorder()
	ProtokollHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PDF %s/%d: Status %d", typ, id, rec.Code)
	}
	return rec
}

func mustExec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	if _, err := models.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// vorschauHelfer sind kurze Bedienschritte für die Szenarien im Browser.
const vorschauHelfer = `
	const feld = id => document.getElementById(id);
	const setze = werte => { for (const [id, wert] of Object.entries(werte)) feld(id).value = wert; };
	const haken = (id, an = true) => { feld(id).checked = an; feld(id).dispatchEvent({type: 'change'}); };
	const strom = variante => {
		haken('strom_vorhanden');
		document.querySelectorAll('input[name="strom_variante"]').forEach(r => { r.checked = r.value === variante; });
	};
	const teich = (index, flaeche) => setze({teich_typ: feld('teich_typ').querySelectorAll('option')[index].value, teich_flaeche: flaeche});
	const obst = (art, menge, preis) => {
		fuegeObstEintragHinzu();
		const zeile = document.querySelectorAll('.obst-eintrag').pop();
		zeile.querySelector('.obst-art').value = art;
		updateObstPreis(zeile.dataset.id);
		zeile.querySelector('.obst-anzahl').value = menge;
		if (preis !== undefined) zeile.querySelector('.obst-einzelpreis').value = preis;
		berechneObstWert(zeile.dataset.id);
	};
	const laube = (werte = {}) => {
		haken('laube_vorhanden');
		setze({laube_bauklasse: 'A4', laube_erstellungsjahr: '2010', laube_grundflaeche: '24', laube_herstellungswert: '20', laube_material: 'holz', ...werte});
	};
	const manuell = werte => { haken('laube_manuell'); setze({laube_begruendung: 'Zustand', ...werte}); };
`

// formularAbschicken sammelt ein, was der Browser beim Speichern senden würde.
const formularAbschicken = `
	return {
		summen: berechneSummen(),
		hinweise: typeof grenzwertHinweise === 'function' ? grenzwertHinweise() : null,
		gueltig: [validateStep1().valid, validateStep3().valid],
		form: feld('wertermittlungForm').querySelectorAll('input,select,textarea')
			.filter(e => e.name && !e.disabled && (!['checkbox', 'radio'].includes(e.type) || e.checked))
			.map(e => [e.name, e.value]),
	};`

// nacheinander bearbeitet die Anfragen einer Seite einzeln. Die Tests hier prüfen
// Beträge und Eingaben; das gleichzeitige Laden der Preistabellen decken die
// Tests in browser_test.go ab.
func nacheinander(e *testEnv) *testEnv {
	var mu sync.Mutex
	return &testEnv{session: e.session, router: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		e.router.ServeHTTP(w, r)
	})}
}

type vorschau struct {
	Summen struct {
		SumA, SumB, SumC, SumD, SumE, SumF, Gesamt float64
	} `json:"summen"`
	Hinweise []string    `json:"hinweise"`
	Gueltig  []bool      `json:"gueltig"`
	Form     [][2]string `json:"form"`
}

func (v vorschau) formular() url.Values {
	form := url.Values{}
	for _, f := range v.Form {
		form.Add(f[0], f[1])
	}
	return form
}

func browserVorschau(t *testing.T, e *testEnv, pfad, script string) vorschau {
	t.Helper()
	result := runBrowser(t, nacheinander(e), vorschauHelfer+script+formularAbschicken, e.session, pfad)
	if len(result.Errors) > 0 {
		t.Fatalf("Skriptfehler: %v", result.Errors)
	}
	var v vorschau
	if err := json.Unmarshal(result.Value, &v); err != nil {
		t.Fatalf("%v: %s", err, result.Value)
	}
	return v
}

// Die Vorschau im Browser muss auf den Cent zeigen, was der Server nach dem
// Absenden desselben Formulars speichert - Beträge wie Hinweise.
func TestVorschauEntsprichtGespeichertemErgebnis(t *testing.T) {
	jahr := time.Now().Year()
	for _, c := range []struct {
		name, script string
		vorher       []string
		zier, laube  float64 // erwartete Beträge, -1 = nur Vergleich
		hinweise     int
	}{
		{name: "alles", zier: 5*4 + 2*5 + 1.5*6 + 1*12 + 40*0.5 + 15*15, laube: -1, script: `laube();
			setze({wege_flaeche: '10.55', wege_qualitaet: '7.5', gemuese_einzelpflanzen_anzahl: '4', gemuese_reihen_meter: '3.5',
				kraeuter_flaeche: '1.2', zier_f1: '5', zier_f2: '2', zier_f3: '1.5', zier_f4: '1', rasen: '40'});
			haken('pforte_vorhanden'); setze({pforte_wert: '75'}); strom('ohne_beleg'); haken('wasser_vorhanden');
			obst('Erdbeere', '12.5'); obst('Apfel', '3', '0.333'); teich(2, '15');`},
		{name: "Teich über der Höchstfläche", zier: 15 * 7, laube: 0, hinweise: 1, script: `teich(1, '18');`},
		{name: "Laube aus diesem Jahr", zier: 0, laube: 20 * 24 * 44.3, script: fmt.Sprintf(`laube({laube_erstellungsjahr: '%d'});`, jahr)},
		{name: "Laube 60 Jahre", zier: 0, laube: 20 * 24 * 44.3 * 0.15,
			script: fmt.Sprintf(`laube({laube_erstellungsjahr: '%d', laube_material: 'stein'});`, jahr-60)},
		{name: "Laube manuell in Prozent", zier: 0, laube: 20 * 24 * 44.3 * 0.15, script: `laube(); manuell({laube_restwert_prozent: '15'});`},
		{name: "Laube über 15 Prozent bestätigt", zier: 0, laube: 20 * 24 * 44.3 * 0.2, hinweise: 1,
			script: `laube(); manuell({laube_restwert_prozent: '20'}); feld('laube_ueberschreitung_bestaetigt').checked = true;`},
		{name: "fester Zeitwert ohne Herstellungswert", zier: 0, laube: 2000, hinweise: 1,
			script: `laube({laube_herstellungswert: ''}); manuell({laube_manuell_zeitwert: '2000'});`},
		{name: "Strom ohne Laube trotz ausgefülltem Baujahr", zier: 0, laube: 0,
			script: `laube({laube_erstellungsjahr: '1990', laube_material: 'stein'}); haken('laube_vorhanden', false); strom('ohne_beleg');`},
		{name: "Strombeleg über dem Höchstbetrag", zier: 0, laube: 0, hinweise: 1,
			script: `strom('mit_beleg'); setze({strom_rechnung_betrag: '2500', strom_rechnung_jahr: '2015'});`},
		{name: "geänderte und doppelte Preise", zier: 50*4 + 10*5.55, laube: 0, script: `setze({zier_f1: '50', zier_f2: '10'});`,
			vorher: []string{`UPDATE zieranpflanzungen SET preis_pro_qm = 5.55 WHERE kategorie = 'F2'`,
				`INSERT INTO zieranpflanzungen (name, kategorie, preis_pro_qm) VALUES ('Zwergkoniferen', 'F1', 8)`}},
		{name: "Mengen und Flächen über den Grenzen", zier: 90 * 4, laube: 20 * 30 * 44.3, hinweise: 4,
			script: fmt.Sprintf(`laube({laube_erstellungsjahr: '%d', laube_grundflaeche: '30'}); setze({wege_flaeche: '60', zier_f1: '90'});
				obst('Rhabarber', '6'); obst('Rhabarber', '6.5');`, jahr)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			seedAll(t, e)
			mustExec(t, `UPDATE parzellen SET groesse = 240 WHERE id = 2`)
			for _, q := range c.vorher {
				mustExec(t, q)
			}
			v := browserVorschau(t, e, "/wertermittlung/2", c.script)
			for schritt, ok := range v.Gueltig {
				if !ok {
					t.Errorf("Prüfung %d der Oberfläche sperrt das Speichern", schritt)
				}
			}
			rec := e.request(t, "/wertermittlung/2", v.formular(), e.session)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("Speichern: Status %d, %s", rec.Code, regexp.MustCompile(`(?s)Fehler beim Speichern.*?</div>`).FindString(rec.Body.String()))
			}
			g := ladeGespeichert(t, 2)
			for _, p := range []struct {
				name           string
				browser, datei float64
			}{
				{"Laube", v.Summen.SumA, g.laube}, {"Baulichkeiten", v.Summen.SumB + v.Summen.SumC, g.baulichkeiten},
				{"Obst", v.Summen.SumD, g.obst}, {"Gemüse", v.Summen.SumE, g.gemuese}, {"Zier", v.Summen.SumF, g.zier},
				{"Gesamt", v.Summen.Gesamt, g.gesamt},
			} {
				if !fast(p.browser, p.datei) {
					t.Errorf("%s: Vorschau %.4f, gespeichert %.4f", p.name, p.browser, p.datei)
				}
			}
			if c.zier >= 0 && !fast(g.zier, c.zier) {
				t.Errorf("Zierwert = %.2f, erwartet %.2f", g.zier, c.zier)
			}
			if c.laube >= 0 && !fast(g.laube, c.laube) {
				t.Errorf("Laubenwert = %.2f, erwartet %.2f", g.laube, c.laube)
			}
			hinweise := g.hinweise(t)
			if len(hinweise) != c.hinweise || strings.Join(hinweise, "\n") != strings.Join(v.Hinweise, "\n") {
				t.Errorf("Hinweise gespeichert: %q\nHinweise im Browser: %q\nerwartet: %d", hinweise, v.Hinweise, c.hinweise)
			}
		})
	}
}

// Nachkommamengen müssen in Zeile, Summe und beim erneuten Öffnen dieselben sein.
func TestObstmengeMitNachkommastellen(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	form := url.Values{"obst_art[]": {"Erdbeere", "Himbeere"}, "obst_anzahl[]": {"12.5", "0.8"},
		"obst_einheit[]": {"m²", "lfm"}, "obst_einzelpreis[]": {"5", "6"}}
	if rec := e.request(t, "/wertermittlung/2", form, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Status %d", rec.Code)
	}
	if g := ladeGespeichert(t, 2); !fast(g.obst, 62.5+4.8) {
		t.Errorf("Obstwert = %.2f, erwartet 67.30", g.obst)
	}
	if body := e.request(t, "/wertermittlung/2", nil, e.session).Body.String(); !strings.Contains(body, `value="12.5"`) || !strings.Contains(body, `value="0.8"`) {
		t.Error("Menge wird beim erneuten Öffnen verändert")
	}
	text := strings.Join(pdfSeiten(t, protokollPDF(t, "wertermittlung", 2).Body.Bytes()), " ")
	for _, want := range []string{"12,5 m²", "0,8 lfm", "62.50 €", "67.30 €"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q fehlt im PDF: %s", want, text)
		}
	}
}

// Unlesbare, negative und unendliche Werte werden mit Feldbezug abgelehnt. Die
// Eingaben bleiben stehen, der gespeicherte Stand bleibt unberührt.
func TestWertermittlungLehntUngueltigeEingabenAb(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	naechstesJahr := fmt.Sprint(time.Now().Year() + 1)
	vorher := ladeGespeichert(t, 1)

	manuell := map[string]string{"laube_manuell": "true", "laube_begruendung": "Zustand", "laube_restwert_prozent": "10"}
	for _, c := range []struct {
		feld, wert, meldung string
		dazu                map[string]string
	}{
		{"laube_grundflaeche", "-5", "Grundfläche", nil},
		{"laube_grundflaeche", "", "Grundfläche", nil},
		{"laube_herstellungswert", "abc", "Herstellungswert", nil},
		{"laube_herstellungswert", "", "Herstellungswert", nil},
		{"laube_erstellungsjahr", "0", "Erstellungsjahr", nil},
		{"laube_erstellungsjahr", naechstesJahr, "Erstellungsjahr", nil},
		{"laube_erstellungsjahr", "20x0", "Erstellungsjahr", nil},
		{"laube_bauklasse", "", "Bauklasse", nil},
		{"laube_restwert_prozent", "-1", "Restwert", manuell},
		{"laube_restwert_prozent", "", "Restwert", manuell},
		{"laube_manuell_zeitwert", "1e999", "Zeitwert", manuell},
		{"laube_begruendung", "  ", "Begründung", manuell},
		{"wege_flaeche", "-1", "Wege", nil},
		{"wege_qualitaet", "99", "Wege", nil},
		{"pforte_wert", "5000", "Pforte", nil},
		{"strom_rechnung_betrag", "-10", "Rechnungsbetrag", map[string]string{"strom_variante": "mit_beleg"}},
		{"strom_rechnung_jahr", naechstesJahr, "Rechnungsjahr", map[string]string{"strom_variante": "mit_beleg"}},
		{"gemuese_einzelpflanzen_anzahl", "-100", "Einzelpflanzen", nil},
		{"gemuese_einzelpflanzen_anzahl", "4.5", "Einzelpflanzen", nil},
		{"gemuese_reihen_meter", "NaN", "Reihenpflanzungen", nil},
		{"kraeuter_flaeche", "-1", "Kräuter", nil},
		{"zier_f1", "viel", "F1", nil},
		{"rasen", "-3", "F8", nil},
		{"teich_flaeche", "1e999", "Gartenteich", nil},
		{"teich_typ", "99", "Gartenteich", nil},
		{"obst_anzahl[]", "-2", "Apfel", nil},
		{"obst_anzahl[]", "", "Apfel", nil},
		{"obst_einzelpreis[]", "x", "Apfel", nil},
	} {
		t.Run(c.feld+"="+c.wert, func(t *testing.T) {
			form := wertermittlungForm()
			for k, v := range c.dazu {
				form.Set(k, v)
			}
			form.Set("zier_f2", "12.55")
			form.Set(c.feld, c.wert)
			rec := e.request(t, "/wertermittlung/1", form, e.session)
			assertVollstaendigeSeite(t, rec, http.StatusOK)
			body := rec.Body.String()
			meldung := regexp.MustCompile(`(?s)Fehler beim Speichern:.*?</div>`).FindString(body)
			if !strings.Contains(meldung, c.meldung) {
				t.Errorf("Meldung ohne Feldbezug %q: %q", c.meldung, meldung)
			}
			if !strings.Contains(eingabefeld(t, body, "zier_f2"), `value="12.55"`) {
				t.Errorf("andere Eingabe verändert: %s", eingabefeld(t, body, "zier_f2"))
			}
			// Auswahlfelder können einen unbekannten Wert nicht darstellen.
			auswahl := strings.HasSuffix(c.feld, "_typ") || c.feld == "wege_qualitaet" || c.feld == "pforte_wert"
			if c.wert != "" && !auswahl && !strings.Contains(body, `value="`+c.wert+`"`) && !strings.Contains(body, ">"+c.wert+"</textarea>") {
				t.Errorf("abgelehnte Eingabe %q ist verloren", c.wert)
			}
			if !strings.Contains(eingabefeld(t, body, "laube_vorhanden"), "checked") {
				t.Error("Haken der Laube ist verloren")
			}
			if ladeGespeichert(t, 1) != vorher {
				t.Fatal("gespeicherte Wertermittlung wurde verändert")
			}
		})
	}
}

// Ungleich lange Obstlisten dürfen den Handler nicht abbrechen.
func TestWertermittlungUnvollstaendigeObstzeilen(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for name, form := range map[string]url.Values{
		"ohne Preise": {"obst_art[]": {"Apfel"}, "obst_anzahl[]": {"2"}},
		"ohne Mengen": {"obst_art[]": {"Apfel"}, "obst_einzelpreis[]": {"25"}},
		"ohne Art":    {"obst_art[]": {""}, "obst_anzahl[]": {"2"}, "obst_einzelpreis[]": {"25"}},
	} {
		t.Run(name, func(t *testing.T) {
			rec := e.request(t, "/wertermittlung/2", form, e.session)
			assertVollstaendigeSeite(t, rec, http.StatusOK)
			if !strings.Contains(rec.Body.String(), "Obst, Zeile 1") {
				t.Error("Meldung nennt die Obstzeile nicht")
			}
		})
	}
	// Eine ganz leere Zeile ist dagegen nur ein nicht benutztes Formularfeld.
	form := url.Values{"obst_art[]": {""}, "obst_anzahl[]": {""}, "obst_einheit[]": {""}, "obst_einzelpreis[]": {""}}
	if rec := e.request(t, "/wertermittlung/2", form, e.session); rec.Code != http.StatusSeeOther {
		t.Errorf("leere Zeile: Status %d", rec.Code)
	}
}

// Überschrittene Richtwerte werden gespeichert, aber überall kenntlich gemacht.
func TestRichtwertUeberschreitungWirdFestgehalten(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	form := wertermittlungForm()
	form.Set("laube_grundflaeche", "30")
	form.Set("laube_manuell", "true")
	form.Set("laube_begruendung", "Gutachten")
	form.Set("laube_manuell_zeitwert", "15000")
	form.Set("wege_flaeche", "60")
	if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Überschreitung abgelehnt: Status %d", rec.Code)
	}
	g := ladeGespeichert(t, 1)
	if !fast(g.laube, 15000) {
		t.Errorf("Laubenwert = %.2f", g.laube)
	}
	// 15 % von 18 x 30 x 44,3 sind 3588,30 €.
	wanted := []string{"30 m²", "24 m²", "15000,00 €", "3588,30 €", "ohne Bestätigung", "60 m²", "40 m²"}
	pdfs := protokollPDF(t, "wertermittlung", g.id).Body.Bytes()
	mailPDF, err := services.GenerateWertermittlungPDFBytes(g.id)
	if err != nil {
		t.Fatal(err)
	}
	var audit string
	if err := models.DB.QueryRow(`SELECT description FROM audit_log WHERE action = 'WERTERMITTLUNG_RICHTWERT_UEBERSCHRITTEN'`).Scan(&audit); err != nil {
		t.Errorf("Audit-Eintrag: %v", err)
	}
	for ort, text := range map[string]string{
		"gespeicherte Hinweise": strings.Join(g.hinweise(t), " "),
		"Akte":                  e.request(t, "/parzellen/1", nil, e.session).Body.String(),
		"Wertermittlung":        e.request(t, "/wertermittlung/1", nil, e.session).Body.String(),
		"PDF":                   strings.Join(pdfSeiten(t, pdfs), " "),
		"Mail-PDF":              strings.Join(pdfSeiten(t, mailPDF), " "),
		"Audit-Log":             audit,
	} {
		for _, want := range wanted {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q fehlt", ort, want)
			}
		}
	}

	// Die Bestätigung gehört zum Protokoll.
	form.Set("laube_ueberschreitung_bestaetigt", "true")
	e.request(t, "/wertermittlung/1", form, e.session)
	if h := strings.Join(ladeGespeichert(t, 1).hinweise(t), " "); !strings.Contains(h, "bewusst bestätigt") {
		t.Errorf("Bestätigung fehlt: %s", h)
	}
	// Ohne Überschreitung bleibt nichts zurück.
	e.request(t, "/wertermittlung/1", wertermittlungForm(), e.session)
	if h := ladeGespeichert(t, 1).hinweise(t); len(h) != 0 {
		t.Errorf("Hinweise ohne Anlass: %q", h)
	}
}

// "Laube vorhanden" ist eine Angabe und kein Rückschluss aus dem Betrag.
func TestLaubeVorhandenBleibtErhalten(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	haken := func(body string) bool { return strings.Contains(eingabefeld(t, body, "laube_vorhanden"), "checked") }

	mustExec(t, `CREATE TRIGGER sperre BEFORE INSERT ON wertermittlungen BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	if !haken(e.request(t, "/wertermittlung/1", wertermittlungForm(), e.session).Body.String()) {
		t.Error("Haken fehlt nach einem Speicherfehler")
	}
	mustExec(t, `DROP TRIGGER sperre`)

	// Ein Restwert von 0 % ist eine Bewertung, keine fehlende Laube.
	form := wertermittlungForm()
	form.Set("laube_manuell", "true")
	form.Set("laube_begruendung", "abgängig")
	form.Set("laube_restwert_prozent", "0")
	if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Restwert 0 %%: Status %d", rec.Code)
	}
	if g := ladeGespeichert(t, 1); g.laube != 0 || !strings.Contains(g.details, `"vorhanden":true`) {
		t.Errorf("Laube 0 €: %.2f, %s", g.laube, g.details)
	}
	body := e.request(t, "/wertermittlung/1", nil, e.session).Body.String()
	if !haken(body) || !strings.Contains(eingabefeld(t, body, "laube_restwert_prozent"), `value="0"`) {
		t.Error("Haken oder Restwert fehlt bei einem Laubenwert von 0 €")
	}

	// Altbestand kennt das Feld noch nicht.
	for name, c := range map[string]struct {
		wert    float64
		details string
		want    bool
	}{
		"mit Betrag":        {4200, `{"laube":{"bauklasse":"A4","erstellungsjahr":2010}}`, true},
		"mit 0 € bewertet":  {0, `{"laube":{"bauklasse":"A4","erstellungsjahr":2010}}`, true},
		"ohne Laube":        {0, `{"laube":{"bauklasse":"","erstellungsjahr":0}}`, false},
		"ohne Einzelangabe": {4200, ``, true},
	} {
		mustExec(t, `UPDATE wertermittlungen SET laube_wert = ?, details = ? WHERE parzelle_id = 1`, c.wert, c.details)
		body := e.request(t, "/wertermittlung/1", nil, e.session).Body.String()
		if haken(body) != c.want {
			t.Errorf("Altbestand %s: Haken = %v", name, !c.want)
		}
		if name == "ohne Laube" {
			// Nicht erfasst heißt leer, nicht 0 und nicht Stein.
			if f := eingabefeld(t, body, "laube_erstellungsjahr"); strings.Contains(f, `value="0"`) {
				t.Errorf("Baujahr mit 0 vorbelegt: %s", f)
			}
			if regexp.MustCompile(`value="stein"[^>]*\sselected`).MatchString(eingabefeld(t, body, "laube_material")) {
				t.Error("Material Stein ohne Angabe vorgewählt")
			}
		}
	}
}

// Alte Datensätze enthalten beim Teich den Preis statt der Kategorie.
func TestTeichtypAusAltbestand(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for alt, neu := range map[string]string{"5": "F5", "7": "F6", "15": "F7"} {
		mustExec(t, `UPDATE wertermittlungen SET zier_wert = 68, details = ? WHERE id = 1`,
			fmt.Sprintf(`{"zier":{"teich_flaeche":4,"teich_typ":"%s"}}`, alt))
		body := e.request(t, "/wertermittlung/1", nil, e.session).Body.String()
		if !regexp.MustCompile(`value="` + neu + `"[^>]*\sselected`).MatchString(eingabefeld(t, body, "teich_typ")) {
			t.Errorf("Teichtyp %s wird nicht als %s angezeigt", alt, neu)
		}
		if g := ladeGespeichert(t, 1); g.zier != 68 {
			t.Errorf("gespeicherter Betrag verändert: %.2f", g.zier)
		}
	}
}

// Fehlt ein Preis in den Stammdaten, wird weder in der API noch beim Speichern
// ein fest hinterlegter Ersatzwert verwendet.
func TestFehlendePreiseSindFehler(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	mustExec(t, `UPDATE zieranpflanzungen SET aktiv = FALSE WHERE kategorie IN ('F4', 'F7')`)
	for _, form := range []url.Values{{"zier_f4": {"50"}}, {"teich_flaeche": {"5"}, "teich_typ": {"F7"}}} {
		rec := e.request(t, "/wertermittlung/2", form, e.session)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kein Preis hinterlegt") {
			t.Errorf("%v: Status %d, Fehler zum fehlenden Preis fehlt", form, rec.Code)
		}
	}
	if v := browserVorschau(t, e, "/wertermittlung/2", `setze({zier_f4: '50'});`); v.Gueltig[1] {
		t.Error("Oberfläche lässt eine Fläche ohne Preis zu")
	}

	mustExec(t, `DELETE FROM bauindex_tabelle`)
	if rec := e.request(t, "/api/bauindex", nil, e.session); rec.Code != http.StatusInternalServerError {
		t.Errorf("/api/bauindex ohne Bauindex: Status %d, %s", rec.Code, rec.Body.String())
	}
	rec := e.request(t, "/wertermittlung/2", wertermittlungForm(), e.session)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Bauindex") {
		t.Errorf("Laube ohne Bauindex: Status %d", rec.Code)
	}
	var n int
	if err := models.DB.QueryRow(`SELECT COUNT(*) FROM wertermittlungen WHERE parzelle_id = 2`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d Wertermittlungen gespeichert (%v)", n, err)
	}
}

// Je Kategorie gibt es im Formular ein Feld, also darf nur ein Preis aktiv sein.
func TestZierkategorieNurEinmalAktiv(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	doppelt := url.Values{"name": {"Zwergkoniferen"}, "kategorie": {"F1"}, "preis_pro_qm": {"8"}}
	if rec := e.request(t, "/admin/zieranpflanzungen", doppelt, e.session); rec.Code == http.StatusSeeOther {
		t.Error("zweiter aktiver Eintrag für F1 angenommen")
	}
	aendern := url.Values{"id": {"1"}, "name": {"Ziersträucher"}, "kategorie": {"F1"}, "preis_pro_qm": {"4,20"}}
	if rec := e.request(t, "/admin/zieranpflanzungen", aendern, e.session); rec.Code != http.StatusSeeOther {
		t.Errorf("Preis ändern: Status %d %s", rec.Code, rec.Body.String())
	}
	mustExec(t, `UPDATE zieranpflanzungen SET aktiv = FALSE WHERE id = 1`)
	if rec := e.request(t, "/admin/zieranpflanzungen", doppelt, e.session); rec.Code != http.StatusSeeOther {
		t.Errorf("Ersatz für den gelöschten Eintrag: Status %d %s", rec.Code, rec.Body.String())
	}
	// Die Beschriftung folgt den Stammdaten.
	result := runBrowser(t, nacheinander(e), `return document.getElementById('zier_f1_label').textContent;`, e.session, "/wertermittlung/2")
	if got := string(result.Value); got != `"F1 - Zwergkoniferen (8.00 €/m²)"` {
		t.Errorf("Beschriftung = %s", got)
	}
}

// Die Oberfläche sperrt dieselben Eingaben, die der Server ablehnt, und lässt
// Überschreitungen der Richtwerte durch.
func TestWertermittlungSkriptPrueftEingaben(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	result := runBrowser(t, nacheinander(e), vorschauHelfer+fmt.Sprintf(`
		const senden = () => { let ok = true; feld('wertermittlungForm').dispatchEvent({type: 'submit', preventDefault() { ok = false; }}); return ok; };
		const ergebnis = {};
		const pruefe = (name, id, wert, zurueck) => {
			setze({[id]: wert});
			ergebnis[name] = senden();
			setze({[id]: zurueck});
		};
		laube();
		ergebnis.start = senden();
		pruefe('grundflaecheNegativ', 'laube_grundflaeche', '-3', '24');
		pruefe('herstellungswertFehlt', 'laube_herstellungswert', '', '20');
		pruefe('baujahrNull', 'laube_erstellungsjahr', '0', '2010');
		pruefe('baujahrZukunft', 'laube_erstellungsjahr', '%d', '2010');
		pruefe('wegeNegativ', 'wege_flaeche', '-1', '');
		pruefe('pflanzenNegativ', 'gemuese_einzelpflanzen_anzahl', '-100', '');
		pruefe('pflanzenGebrochen', 'gemuese_einzelpflanzen_anzahl', '4.5', '');
		feld('zier_f1').validity.badInput = true;
		ergebnis.unlesbar = senden();
		feld('zier_f1').validity.badInput = false;
		pruefe('ueberschreitung', 'zier_f1', '900', '');
		manuell({laube_manuell_zeitwert: '15000'});
		ergebnis.zeitwertUnbestaetigt = senden();
		feld('laube_ueberschreitung_bestaetigt').checked = true;
		ergebnis.zeitwertBestaetigt = senden();
		return ergebnis;`, time.Now().Year()+1), e.session, "/wertermittlung/2")
	want := `{"start":true,"grundflaecheNegativ":false,"herstellungswertFehlt":false,"baujahrNull":false,"baujahrZukunft":false,` +
		`"wegeNegativ":false,"pflanzenNegativ":false,"pflanzenGebrochen":false,"unlesbar":false,"ueberschreitung":true,` +
		`"zeitwertUnbestaetigt":false,"zeitwertBestaetigt":true}`
	if got := string(result.Value); got != want || len(result.Errors) > 0 {
		t.Errorf("Speichern möglich = %s\nerwartet          %s\nFehler: %v", got, want, result.Errors)
	}
}

// Rechtshinweis, Erklärungen und Unterschriften stehen in jedem Protokoll, egal
// wo auf der Seite die Tabellen enden, und nie über zwei Seiten verteilt.
func TestWertermittlungPDFImmerMitUnterschriftenblock(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for zeilen := 0; zeilen <= 60; zeilen++ {
		w, err := models.GetWertermittlungByParzelleID(1)
		if err != nil {
			t.Fatal(err)
		}
		w.Details.Obst = nil
		for i := 0; i < zeilen; i++ {
			w.Details.Obst = append(w.Details.Obst, models.ObstDetail{ID: i + 1, Art: "Apfel", Anzahl: 1, Einheit: "Stück", EinzelPreis: 25, GesamtWert: 25})
		}
		if zeilen < 3 { // kurzes Protokoll ohne Laube und Baulichkeiten
			w.Details.Laube, w.Details.Baulichkeiten = models.LaubeDetails{}, nil
		} else if zeilen == 3 {
			w.Details.Laube = models.LaubeDetails{Grundflaeche: 20, Bauklasse: "A4"}
		}
		if err := w.Save(); err != nil {
			t.Fatal(err)
		}
		seiten := pdfSeiten(t, protokollPDF(t, "wertermittlung", 1).Body.Bytes())
		block := ""
		for _, s := range seiten {
			if strings.Contains(s, "Wertermittlungskommission") {
				block = s
			}
		}
		for _, want := range []string{"Wertermittler/in 3", "binnen 2 Wochen", "Einspruch", "Wertermittlung einverstanden",
			"Vereins-Stempel", "Unterschrift Vorsitzende/r", "zur Einsicht erhalten",
			"scheidende/r Pächter/in", "Nachfolgepächter/in"} {
			if !strings.Contains(block, want) {
				t.Fatalf("%d Obstzeilen, %d Seiten: %q fehlt im Unterschriftenblock", zeilen, len(seiten), want)
			}
		}
	}

	mail, err := services.GenerateWertermittlungPDFBytes(1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(pdfSeiten(t, mail), " "), "binnen 2 Wochen") {
		t.Error("Einspruchshinweis fehlt im versandten Protokoll")
	}
}

func TestBerechneStromRestwert(t *testing.T) {
	jahr := time.Now().Year()
	for _, c := range []struct {
		wert    float64
		baujahr int
		prozent float64
		want    float64
	}{
		{950, jahr, 3, 950}, {950, jahr - 10, 3, 665}, {950, jahr - 10, 2, 760},
		{950, jahr - 60, 3, 95}, {0, jahr, 3, 0},
	} {
		if got := berechneStromRestwert(c.wert, c.baujahr, jahr, c.prozent, 10); !fast(got, c.want) {
			t.Errorf("%+v: %.2f", c, got)
		}
	}
}
