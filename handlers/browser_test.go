package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

// browserResult ist das, was ein Szenario in testdata/browser.js ausgelöst hat.
type browserResult struct {
	HTML []struct {
		ID   string `json:"id"`
		HTML string `json:"html"`
	} `json:"html"`
	Text     []string        `json:"text"`
	Confirms []string        `json:"confirms"`
	Errors   []string        `json:"errors"`
	Value    json.RawMessage `json:"value"`
}

func (b browserResult) allHTML() string {
	var sb strings.Builder
	for _, h := range b.HTML {
		sb.WriteString(h.HTML)
	}
	return sb.String()
}

// runBrowser lädt eine Seite über die echten Handler und führt ihre Skripte mit
// node aus. script läuft danach im Kontext der Seite.
func runBrowser(t *testing.T, e *testEnv, script string, session *services.Session, page string) browserResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node ist nicht installiert")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "session_id", Value: session.ID})
		e.router.ServeHTTP(w, r)
	}))
	defer srv.Close()

	cmd := exec.Command(node, filepath.Join(testdataDir, "browser.js"), srv.URL, page)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var result browserResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("Ausgabe: %v\n%s", err, stdout.String())
	}
	return result
}

// testdataDir absolut, weil newTestEnv das Arbeitsverzeichnis wechselt.
var testdataDir, _ = filepath.Abs("testdata")

const xssPayload = `"></option></select><img src=x onerror='alert(1)'>`

// assertEntschaerft prüft, dass die Schadeingabe ankommt, aber nur maskiert.
func assertEntschaerft(t *testing.T, result browserResult) {
	t.Helper()
	html := result.allHTML()
	if strings.Contains(html, "<img") || strings.Contains(html, `"></option></select>`) {
		t.Errorf("Datenbankwert landet als Markup in der Seite: %s", html)
	}
	if !strings.Contains(html, "&lt;img src=x") && !strings.Contains(strings.Join(result.Text, "\n"), "<img src=x") {
		t.Errorf("Wert kommt gar nicht in der Seite an: %s", html)
	}
	if len(result.Errors) > 0 {
		t.Errorf("Skriptfehler: %v", result.Errors)
	}
}

func TestRechnungsvorschauMaskiertPaechterdaten(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	// Die Vorschau zeigt den Pächter bei der Erfassung, deshalb nach jeder
	// Änderung neu ablesen.
	ablesen := func() {
		t.Helper()
		if _, err := models.DB.Exec(`DELETE FROM wasser`); err != nil {
			t.Fatal(err)
		}
		if err := (&models.Wasser{ParzelleID: 1, Monat: 3, Jahr: 2026}).Save(); err != nil {
			t.Fatal(err)
		}
	}

	for _, feld := range []string{"nummer", "paechter_name", "paechter_strasse", "paechter_hausnr", "paechter_ort"} {
		t.Run(feld, func(t *testing.T) {
			// Derselbe Weg wie in der Anwendung: Parzelle bearbeiten, Vorschau öffnen.
			form := url.Values{"nummer": {"12a"}, "groesse": {"312.5"}, "paechter_name": {"Erika"}, "paechter_ort": {"Hamburg"}, "paechter_aenderung": {"wechsel"}}
			form.Set(feld, xssPayload)
			if rec := e.request(t, "/parzellen/1/edit", form, e.session); rec.Code != http.StatusSeeOther {
				t.Fatalf("Speichern: Status %d", rec.Code)
			}
			ablesen()
			assertEntschaerft(t, runBrowser(t, e, previewScript, e.session, "/abrechnung"))
		})
	}

	t.Run("Vereinsname", func(t *testing.T) {
		if err := (&models.OrganizationSettings{Name: xssPayload}).Save(); err != nil {
			t.Fatal(err)
		}
		e.request(t, "/parzellen/1/edit", url.Values{"nummer": {"12a"}, "groesse": {"312.5"}, "paechter_aenderung": {"wechsel"}}, e.session)
		assertEntschaerft(t, runBrowser(t, e, previewScript, e.session, "/abrechnung"))
	})

	t.Run("Adresse nur als Freitext", func(t *testing.T) {
		if err := (&models.OrganizationSettings{Name: "Verein"}).Save(); err != nil {
			t.Fatal(err)
		}
		// Altbestand ohne Einzelfelder: die Vorschau fällt auf paechter_adress zurück.
		if _, err := models.DB.Exec(`UPDATE parzellen SET paechter_strasse='', paechter_hausnr='', paechter_plz='',
			paechter_ort='', paechter_name='Erika', paechter_adress=? WHERE id=1`, xssPayload); err != nil {
			t.Fatal(err)
		}
		ablesen()
		assertEntschaerft(t, runBrowser(t, e, previewScript, e.session, "/abrechnung"))
	})
}

const previewScript = `
	document.getElementById('invoiceParzelleSelect').value = '1';
	document.getElementById('invoiceMonth').value = '3';
	document.getElementById('invoiceYear').value = '2026';
	previewInvoice();`

func TestWertermittlungMaskiertObstarten(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	for _, feld := range []string{"name", "einheit"} {
		t.Run(feld, func(t *testing.T) {
			form := url.Values{"name": {"Testobst " + feld}, "kategorie": {"E1"}, "einheit": {"Stück"}, "standardpreis": {"5"}, "max_anzahl": {"9"}}
			form.Set(feld, xssPayload)
			if rec := e.request(t, "/admin/obstarten", form, e.session); rec.Code != http.StatusSeeOther {
				t.Fatalf("Speichern: Status %d", rec.Code)
			}
			assertEntschaerft(t, runBrowser(t, e, "fuegeObstEintragHinzu();", e.session, "/wertermittlung/2"))
			if _, err := models.DB.Exec("DELETE FROM obstarten WHERE name = ?", form.Get("name")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMailverlaufMaskiertInhalte(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	if err := (&models.EmailLog{ParzelleID: 1, Recipient: xssPayload, Subject: xssPayload, Message: xssPayload,
		Status: "failed", ErrorMessage: xssPayload}).Save(); err != nil {
		t.Fatal(err)
	}
	assertEntschaerft(t, runBrowser(t, e, "loadParzelleMailHistory(1);", e.session, "/parzellen/1"))
}

// Fehlertexte des Servers können Eingaben enthalten und dürfen in den
// Einstellungen nicht als Markup erscheinen.
func TestEinstellungenZeigenServerfehlerAlsText(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	if _, err := models.DB.Exec(`CREATE TRIGGER sperre BEFORE UPDATE ON organization_settings
		BEGIN SELECT RAISE(ABORT, '"></option></select><img src=x onerror=alert(1)>'); END`); err != nil {
		t.Fatal(err)
	}
	result := runBrowser(t, e, `document.getElementById('organizationForm').dispatchEvent({type: 'submit', preventDefault() {}});`,
		e.session, "/admin/verwaltung")
	assertEntschaerft(t, result)
	if strings.Contains(strings.Join(result.Text, "\n")+result.allHTML(), "gespeichert") {
		t.Error("Erfolgsmeldung trotz Serverfehler")
	}
}

// Die Skripte der Wertermittlung müssen das eigene Formular treffen und nicht
// das Abmelde-Formular der Navigation, das davor im Dokument steht.
func TestWertermittlungSkripteBindenEigenesFormular(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	result := runBrowser(t, e, `
		const formular = document.getElementById('wertermittlungForm');
		const abmelden = document.querySelector('form');
		return {
			formular: Object.keys(formular.listeners).sort().join(),
			abmelden: abmelden === formular ? 'fehlt' : Object.keys(abmelden.listeners).join(),
		};`, e.session, "/wertermittlung/1")
	if got, want := string(result.Value), `{"formular":"change,input,submit","abmelden":""}`; got != want {
		t.Errorf("Ereignisse = %s, erwartet %s", got, want)
	}
}

func TestRechnungsjahrIstLaufendesJahr(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	rec := e.request(t, "/abrechnung", nil, e.session)
	feld := rec.Body.String()
	feld = feld[strings.Index(feld, `id="invoiceYear"`):]
	if feld = feld[:strings.Index(feld, ">")]; strings.Contains(feld, "value=") {
		t.Errorf("Jahr ist fest im Markup hinterlegt: %s", feld)
	}

	jahr := time.Now().Year()
	result := runBrowser(t, e, `
		document.getElementById('invoiceMonth').value = '3';
		document.getElementById('bulkParzelleSelect').selectedOptions = [{value: '1'}, {value: '2'}];
		sendBulkEmails();
		return document.getElementById('invoiceYear').value;`, e.session, "/abrechnung")
	if got := strings.Trim(string(result.Value), `"`); got != fmt.Sprint(jahr) {
		t.Errorf("Vorbelegung = %s, erwartet %d", got, jahr)
	}
	if want := fmt.Sprintf("03/%d", jahr); len(result.Confirms) != 1 || !strings.Contains(result.Confirms[0], want) {
		t.Errorf("Rückfrage zum Sammelversand nennt den Zeitraum %s nicht: %v", want, result.Confirms)
	}
}

// Die Oberfläche darf nur Erfolg melden, wenn der Server Erfolg gemeldet hat.
func TestAbrechnungMeldetServerfehler(t *testing.T) {
	const wasser = `currentParzelleId = '1';
		document.getElementById('wasser_monat').value = '3';
		document.getElementById('wasser_verbrauch').value = '1';
		document.getElementById('wasser_kosten').value = '1';
		saveWasser();`
	strom := strings.NewReplacer("wasser_", "strom_", "saveWasser", "saveStrom").Replace(wasser)

	e := newTestEnv(t)
	seedAll(t, e)
	sql := func(statements ...string) {
		for _, statement := range statements {
			if _, err := models.DB.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Die Schritte bauen aufeinander auf: erst alles, was scheitert, danach das
	// erfolgreiche Löschen derselben Einträge.
	pruefe := func(name, script, want string, erfolg bool) {
		t.Run(name, func(t *testing.T) {
			result := runBrowser(t, e, script, e.session, "/abrechnung")
			text := strings.Join(result.Text, "\n")
			if !strings.Contains(text, want) {
				t.Errorf("Meldung %q fehlt: %q", want, text)
			}
			if !erfolg && (strings.Contains(text, "gelöscht") || strings.Contains(text, "gespeichert") || strings.Contains(text, "SyntaxError")) {
				t.Errorf("irreführende Meldung: %q", text)
			}
			if len(result.Errors) > 0 {
				t.Errorf("unbehandelte Fehler: %v", result.Errors)
			}
		})
	}

	pruefe("Wassermonat doppelt", wasser, "bereits ein Wassereintrag", false)
	pruefe("Strommonat doppelt", strom, "bereits ein Stromeintrag", false)
	pruefe("Vorschau für gelöschte Parzelle", strings.Replace(previewScript, "= '1'", "= '999'", 1), "Parzelle not found", false)

	sql("CREATE TRIGGER sperre_w BEFORE DELETE ON wasser BEGIN SELECT RAISE(ABORT, 'Loeschen gesperrt'); END",
		"CREATE TRIGGER sperre_s BEFORE DELETE ON strom BEGIN SELECT RAISE(ABORT, 'Loeschen gesperrt'); END")
	pruefe("Wasser löschen scheitert", "deleteWasser(1);", "Loeschen gesperrt", false)
	pruefe("Strom löschen scheitert", "deleteStrom(1);", "Loeschen gesperrt", false)
	sql("DROP TRIGGER sperre_w", "DROP TRIGGER sperre_s")
	pruefe("Wasser löschen gelingt", "deleteWasser(1);", "Wassereintrag gelöscht", true)
	pruefe("Strom löschen gelingt", "deleteStrom(1);", "Stromeintrag gelöscht", true)

	// Antwort der Middleware statt des Handlers.
	pruefe("Sitzung abgelaufen", `await fetch('/logout', {method: 'POST', redirect: 'manual'}); deleteWasser(1);`, "Sitzung", false)
}

// Ein bereits erfasster Monat ist eine Eingabekollision und kein Serverfehler.
func TestAblesungDoppelterMonatLiefert409(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	for _, art := range []string{"wasser", "strom"} {
		req := httptest.NewRequest(http.MethodPost, "/parzellen/1/"+art,
			strings.NewReader(fmt.Sprintf(`{"monat":3,"jahr":%d,"verbrauch":1,"kosten":1}`, time.Now().Year())))
		req.AddCookie(&http.Cookie{Name: "session_id", Value: e.session.ID})
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "UNIQUE") {
			t.Errorf("%s: %d %q", art, rec.Code, rec.Body.String())
		}
	}
}
