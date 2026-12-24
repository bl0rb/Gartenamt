package handlers

import (
	"mime"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

func anzahlInspektionen(t *testing.T) int {
	t.Helper()
	var n int
	if err := models.DB.QueryRow(`SELECT COUNT(*) FROM inspektionen WHERE parzelle_id = 2`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Freitext-Auflagen und die Toiletten-Bestätigung gehören zum Protokoll und
// müssen überall ankommen, wo die Inspektion gezeigt wird.
func TestInspektionSpeichertAuflagenUndBestaetigung(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	const auflage = "Schuppen an der Nordgrenze entfernen"
	form := url.Values{"weitere_auflagen": {auflage}, "frist": {"2030-10-01"}, "keine_toiletten": {"true"}}
	if rec := e.request(t, "/inspektion/2", form, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Speichern: Status %d", rec.Code)
	}
	var id int
	var text string
	var toiletten bool
	if err := models.DB.QueryRow(`SELECT id, COALESCE(weitere_auflagen, ''), keine_toiletten FROM inspektionen WHERE parzelle_id = 2`).
		Scan(&id, &text, &toiletten); err != nil {
		t.Fatal(err)
	}
	if text != auflage || !toiletten {
		t.Errorf("gespeichert: %q, %v", text, toiletten)
	}
	mail, err := services.GenerateInspektionPDFBytes(id)
	if err != nil {
		t.Fatal(err)
	}
	for ort, inhalt := range map[string]string{
		"Akte":       e.request(t, "/parzellen/2", nil, e.session).Body.String(),
		"Inspektion": e.request(t, "/inspektion/2", nil, e.session).Body.String(),
		"PDF":        strings.Join(pdfSeiten(t, protokollPDF(t, "inspektion", id).Body.Bytes()), " "),
		"Mail-PDF":   strings.Join(pdfSeiten(t, mail), " "),
	} {
		for _, want := range []string{auflage, "keine illegalen Toiletten-Systeme: bestätigt"} {
			if !strings.Contains(inhalt, want) {
				t.Errorf("%s: %q fehlt", ort, want)
			}
		}
	}
	if body := e.request(t, "/protokolle", nil, e.session).Body.String(); !strings.Contains(body, "Weitere Auflagen") {
		t.Error("Protokollübersicht zeigt nur 0 Mängel")
	}
}

// Die Regel des Formulars gilt auch auf dem Server; Eingaben bleiben erhalten.
func TestInspektionPrueftAufDemServer(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for name, c := range map[string]struct {
		form    url.Values
		meldung string
	}{
		"leer":                   {url.Values{}, "mindestens einen Mangel"},
		"nur Leerzeichen":        {url.Values{"weitere_auflagen": {"  "}}, "mindestens einen Mangel"},
		"Mangel ohne Frist":      {url.Values{"mangel_3": {"true"}}, "Frist"},
		"unlesbare Frist":        {url.Values{"mangel_3": {"true"}, "frist": {"1.10.2030"}}, "Frist"},
		"einwandfrei mit Mangel": {url.Values{"mangel_3": {"true"}, "frist": {"2030-10-01"}, "auflagen_erfuellt": {"true"}}, "einwandfrei"},
	} {
		t.Run(name, func(t *testing.T) {
			c.form.Set("keine_toiletten", "true")
			rec := e.request(t, "/inspektion/2", c.form, e.session)
			assertVollstaendigeSeite(t, rec, http.StatusOK)
			body := rec.Body.String()
			start := strings.Index(body, `<div class="alert alert-danger" role="alert">`)
			if start < 0 || !strings.Contains(body[start:strings.Index(body, "<form method=\"POST\" id=")], c.meldung) {
				t.Errorf("Meldung %q fehlt", c.meldung)
			}
			if !strings.Contains(eingabefeld(t, body, "keine_toiletten"), "checked") {
				t.Error("Toiletten-Bestätigung ist verloren")
			}
			if c.form.Get("mangel_3") == "true" && !strings.Contains(eingabefeld(t, body, "mangel_3"), "checked") {
				t.Error("angehakter Mangel ist verloren")
			}
			if n := anzahlInspektionen(t); n != 0 {
				t.Errorf("%d Inspektionen gespeichert", n)
			}
		})
	}
	for i, form := range []url.Values{
		{"auflagen_erfuellt": {"true"}},
		{"mangel_3": {"true"}, "frist": {"2030-10-01"}},
		{"weitere_auflagen": {"Hinweis ohne Frist"}},
	} {
		if rec := e.request(t, "/inspektion/2", form, e.session); rec.Code != http.StatusSeeOther {
			t.Errorf("gültige Inspektion %v: Status %d", form, rec.Code)
		}
		if n := anzahlInspektionen(t); n != i+1 {
			t.Errorf("%d Inspektionen, erwartet %d", n, i+1)
		}
	}
}

// Die Prüfung muss am Inspektionsformular hängen, nicht am Abmelde-Formular der
// Navigation, das davor im Dokument steht.
func TestInspektionPruefungBindetEigenesFormular(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	result := runBrowser(t, e, `
		const [abmelden, formular] = document.querySelectorAll('form');
		const senden = f => { let gestoppt = false; f.dispatchEvent({type: 'submit', preventDefault() { gestoppt = true; }}); return gestoppt; };
		const ergebnis = {abmelden: senden(abmelden), leer: senden(formular)};
		document.getElementById('mangel_1').checked = true;
		document.getElementById('frist').value = '';
		ergebnis.ohneFrist = senden(formular);
		document.getElementById('frist').value = '2030-10-01';
		ergebnis.vollstaendig = senden(formular);
		return ergebnis;`, e.session, "/inspektion/2")
	if got, want := string(result.Value), `{"abmelden":false,"leer":true,"ohneFrist":true,"vollstaendig":false}`; got != want {
		t.Errorf("Absenden gestoppt = %s, erwartet %s", got, want)
	}
}

func TestInspektionPDFDateiname(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for nummer, want := range map[string]string{"A 12": "A_12", "3;4": "34", `Süd "7"`: "Sd_7"} {
		mustExec(t, `UPDATE parzellen SET nummer = ? WHERE id = 1`, nummer)
		header := protokollPDF(t, "inspektion", 1).Header().Get("Content-Disposition")
		art, params, err := mime.ParseMediaType(header)
		if err != nil || art != "attachment" {
			t.Errorf("%s: ungültiger Header %q: %v", nummer, header, err)
			continue
		}
		if name := params["filename"]; !strings.HasPrefix(name, "inspektion_"+want+"_") || !strings.HasSuffix(name, ".pdf") {
			t.Errorf("%s: Dateiname %q", nummer, name)
		}
	}
}

func TestParzellenformularPrueftPflichtfelder(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for name, c := range map[string]struct {
		feld, wert, meldung string
	}{
		"Nummer leer":              {"nummer", " ", "Parzellennummer"},
		"Größe leer":               {"groesse", "", "Größe"},
		"Größe negativ":            {"groesse", "-300", "Größe"},
		"Größe null":               {"groesse", "0", "Größe"},
		"Größe unlesbar":           {"groesse", "abc", "Größe"},
		"Größe unendlich":          {"groesse", "1e999", "Größe"},
		"Kündigungsdatum unlesbar": {"kuendigung_datum", "31.02.2026", "Kündigungsdatum"},
		"PLZ unlesbar":             {"paechter_plz", "abc", "PLZ"},
	} {
		for _, pfad := range []string{"/parzellen/neu", "/parzellen/1/edit"} {
			t.Run(name+pfad, func(t *testing.T) {
				form := url.Values{"nummer": {"77"}, "groesse": {"250.5"}, "kuendigung_datum": {"2026-01-31"}, "notizen": {"neue Notiz"}}
				form.Set(c.feld, c.wert)
				rec := e.request(t, pfad, form, e.session)
				assertVollstaendigeSeite(t, rec, http.StatusOK)
				body := rec.Body.String()
				start := strings.Index(body, `alert-danger`)
				if start < 0 || !strings.Contains(body[start:start+300], c.meldung) {
					t.Fatalf("Meldung %q fehlt", c.meldung)
				}
				for feld := range form {
					wert := strings.TrimSpace(form.Get(feld))
					if !strings.Contains(body, `value="`+wert+`"`) && !strings.Contains(body, ">"+wert+"</textarea>") {
						t.Errorf("Eingabe %s=%q ist verloren", feld, wert)
					}
				}
				var n int
				if err := models.DB.QueryRow(`SELECT COUNT(*) FROM parzellen WHERE nummer NOT IN ('12a', '13') OR notizen = 'neue Notiz'`).Scan(&n); err != nil || n != 0 {
					t.Errorf("%d Parzellen verändert (%v)", n, err)
				}
			})
		}
	}
	rec := e.request(t, "/parzellen/1/edit", url.Values{"nummer": {"12b"}, "groesse": {"250,5"}, "paechter_name": {"Erika Muster"}}, e.session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("gültige Eingabe: Status %d", rec.Code)
	}
	if p, err := models.GetParzelleByID(1); err != nil || p.Groesse != 250.5 || p.Nummer != "12b" || p.KuendigungDatum != nil {
		t.Errorf("gespeichert: %+v, %v", p, err)
	}
}
