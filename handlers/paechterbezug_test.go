package handlers

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
	"github.com/bl0rb/gartenamt/services/smtptest"
)

// bearbeiten schickt das Parzellenformular mit den übergebenen Pächterdaten ab.
func (e *testEnv) bearbeiten(t *testing.T, id int, name, email, aenderung string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"nummer": {fmt.Sprint("A", id)}, "groesse": {"300"}, "paechter_name": {name}, "email": {email}}
	if aenderung != "" {
		form.Set("paechter_aenderung", aenderung)
	}
	return e.request(t, fmt.Sprintf("/parzellen/%d/edit", id), form, e.session)
}

func (e *testEnv) wechsel(t *testing.T, id int, name, email string) {
	t.Helper()
	if rec := e.bearbeiten(t, id, name, email, "wechsel"); rec.Code != http.StatusSeeOther {
		t.Fatalf("Pächterwechsel: Status %d", rec.Code)
	}
}

func (e *testEnv) senden(t *testing.T, id int, anhaenge, zusatz string) (int, parzelleEmailResult) {
	t.Helper()
	rec := e.postJSON(t.Context(), fmt.Sprintf("/parzellen/%d/email/send", id),
		fmt.Sprintf(`{"month":3,"year":2026,"subject":"Rechnung","message":"Text","attachment_types":[%s]%s}`, anhaenge, zusatz))
	var result parzelleEmailResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return rec.Code, result
}

func pdfText(t *testing.T, pdf []byte) string {
	t.Helper()
	return strings.Join(pdfSeiten(t, pdf), " ")
}

func pruefeText(t *testing.T, ort, text string, mit, ohne []string) {
	t.Helper()
	for _, want := range mit {
		if !strings.Contains(text, want) {
			t.Errorf("%s: %q fehlt: %s", ort, want, text)
		}
	}
	for _, verboten := range ohne {
		if strings.Contains(text, verboten) {
			t.Errorf("%s: %q darf nicht vorkommen: %s", ort, verboten, text)
		}
	}
}

const rechnungPDF = "/parzellen/1/invoice/pdf?month=3&year=2026&type="

// Eine Rechnung bleibt nach dem Pächterwechsel die des Vorgängers, im PDF, im
// Sammelexport, in der Vorschau und beim Versand.
func TestRechnungGehoertDemPaechterDerErfassung(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	e.wechsel(t, 1, "Bernd Neu", "neu@example.org")

	mit, ohne := []string{"Person 1"}, []string{"Bernd Neu"}
	pruefeText(t, "PDF", pdfText(t, e.request(t, rechnungPDF+"wasser", nil, e.session).Body.Bytes()), mit, ohne)

	req := httptest.NewRequest(http.MethodGet, "/abrechnung/export?parzelle_ids=1", nil)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: e.session.ID})
	rec := httptest.NewRecorder()
	middleware.RequirePermission("invoices.manage", AdminBulkInvoiceExportHandler)(rec, req)
	archiv, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	datei, err := archiv.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	inhalt, _ := io.ReadAll(datei)
	pruefeText(t, "ZIP", pdfText(t, inhalt), mit, ohne)

	pruefeText(t, "Vorschau", runBrowser(t, e, previewScript, e.session, "/abrechnung").allHTML(), mit, ohne)

	// Der Versand geht nicht unbemerkt an jemand anderen als den heutigen Pächter.
	code, result := e.senden(t, 1, `"wasser"`, "")
	if code != http.StatusConflict || result.Status != "tenant_changed" || empfaenger(server) != "" {
		t.Errorf("ohne Bestätigung: %d %+v, Zustellungen %q", code, result, empfaenger(server))
	}
	pruefeText(t, "Rückfrage", result.Error, []string{"Person 1", "p1@example.org", "Bernd Neu", "neu@example.org"}, nil)
	code, result = e.senden(t, 1, `"info","wasser"`, `,"confirm_tenant":true`)
	if code != http.StatusOK || result.Recipient != "p1@example.org" || empfaenger(server) != "p1@example.org" {
		t.Errorf("mit Bestätigung: %d %+v, Zustellungen %q", code, result, empfaenger(server))
	}
}

// Ohne erfassten Pächter wird nichts geraten: Das PDF sagt es, der Versand
// fragt, und erst die ausdrückliche Zuordnung macht den heutigen zum Empfänger.
func TestAltbestandWirdNurAusdruecklichZugeordnet(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	mustExec(t, `UPDATE wasser SET paechter_name = NULL, paechter_adresse = NULL, paechter_email = NULL`)
	ohnePaechter := `SELECT COUNT(*) FROM wasser WHERE paechter_name IS NULL`

	pruefeText(t, "PDF", pdfText(t, e.request(t, rechnungPDF+"wasser", nil, e.session).Body.Bytes()),
		[]string{"Pächter nicht erfasst"}, []string{"Person 1"})
	code, result := e.senden(t, 1, `"wasser"`, "")
	if code != http.StatusConflict || result.Status != "tenant_unassigned" {
		t.Errorf("Einzelversand: %d %+v", code, result)
	}
	pruefeText(t, "Rückfrage", result.Error, []string{"Pächter nicht erfasst", "Person 1", "p1@example.org"}, []string{"Achtung"})
	if got := stati(e.sammelversand(t, "1,3", "")); got != "tenant_unassigned tenant_unassigned" {
		t.Errorf("Sammelversand: %s", got)
	}
	// Eine andere Freigabe ersetzt die Zuordnung nicht.
	if code, _ := e.senden(t, 1, `"wasser"`, `,"resend":true,"confirm_tenant":true`); code != http.StatusConflict {
		t.Errorf("fremde Freigabe: %d", code)
	}
	if n := lesefehlerZaehlen(t, ohnePaechter); n != 3 || empfaenger(server) != "" {
		t.Errorf("ohne Zustimmung: %d Ablesungen offen, Zustellungen %q", n, empfaenger(server))
	}

	if got := stati(e.sammelversand(t, "1", `,"assign_tenant":true`)); got != "sent" || empfaenger(server) != "p1@example.org" {
		t.Errorf("nach Zustimmung: %s, Zustellungen %q", got, empfaenger(server))
	}
	if n := lesefehlerZaehlen(t, ohnePaechter); n != 2 {
		t.Errorf("%d Ablesungen offen, erwartet 2", n)
	}
	pruefeText(t, "PDF nach Zuordnung", pdfText(t, e.request(t, rechnungPDF+"wasser", nil, e.session).Body.Bytes()),
		[]string{"Person 1"}, []string{"nicht erfasst"})
	var alt, neu, wer string
	if err := models.DB.QueryRow(`SELECT old_values, new_values, username FROM audit_log WHERE action = 'PAECHTER_ZUGEORDNET'`).Scan(&alt, &neu, &wer); err != nil ||
		alt != "null" || !strings.Contains(neu, "Person 1") || wer != "chefin" {
		t.Errorf("Audit: %q -> %q von %q, %v", alt, neu, wer, err)
	}

	// Stammt der Vorgang aus der Zeit vor dem Wechsel, sagt es die Rückfrage.
	e.wechsel(t, 3, "Bernd Neu", "neu@example.org")
	if _, result := e.senden(t, 3, `"wasser"`, ""); !strings.Contains(result.Error, "Achtung") {
		t.Errorf("Hinweis auf den Pächterwechsel fehlt: %s", result.Error)
	}

	// Zuordnen ohne Versand, für gedruckte Rechnungen.
	rec := e.postJSON(t.Context(), "/parzellen/2/invoice/assign", `{"month":3,"year":2026}`)
	if rec.Code != http.StatusOK || lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wasser WHERE parzelle_id = 2 AND paechter_name = 'Person 2'`) != 1 {
		t.Errorf("Zuordnen: %d %s", rec.Code, rec.Body)
	}
	e.wechsel(t, 2, "Bernd Neu", "")
	e.postJSON(t.Context(), "/parzellen/2/invoice/assign", `{"month":3,"year":2026}`)
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wasser WHERE paechter_name = 'Bernd Neu'`); n != 0 {
		t.Error("bereits erfasster Pächter wurde ersetzt")
	}
}

func TestVerschiedenePaechterInEinerSendung(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	e.wechsel(t, 1, "Bernd Neu", "neu@example.org")
	if err := (&models.Strom{ParzelleID: 1, Monat: 3, Jahr: 2026, Kosten: 5}).Save(); err != nil {
		t.Fatal(err)
	}
	const alles = `,"assign_tenant":true,"confirm_tenant":true`
	code, result := e.senden(t, 1, `"wasser","strom"`, alles)
	if code != http.StatusBadRequest || !strings.Contains(result.Error, "verschiedenen Pächtern") || empfaenger(server) != "" {
		t.Errorf("gemeinsam: %d %+v, Zustellungen %q", code, result, empfaenger(server))
	}
	if rec := e.request(t, rechnungPDF+"both", nil, e.session); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "einzeln") {
		t.Errorf("gemeinsames PDF: %d", rec.Code)
	}
	e.senden(t, 1, `"wasser"`, alles)
	e.senden(t, 1, `"strom"`, "")
	if got := empfaenger(server); got != "p1@example.org neu@example.org" {
		t.Errorf("einzeln: %s", got)
	}

	// Auch eine Zuordnung darf Unterlagen zweier Pächter nicht zusammenführen.
	mustExec(t, `UPDATE strom SET paechter_name = NULL, paechter_adresse = NULL, paechter_email = NULL`)
	if code, result := e.senden(t, 1, `"wasser","strom"`, alles+`,"resend":true`); code != http.StatusBadRequest {
		t.Errorf("teilweise erfasst: %d %+v", code, result)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM strom WHERE paechter_name IS NULL`); n != 1 {
		t.Error("abgelehnte Sendung hat zugeordnet")
	}
}

// Fehlte nur die Mailadresse, hilft Nachtragen und Wiederholen weiterhin.
func TestNachgetrageneMailadresse(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	if _, result := e.senden(t, 2, `"wasser"`, ""); !strings.Contains(result.Error, "Keine E-Mail-Adresse") {
		t.Errorf("ohne Adresse: %+v", result)
	}
	if rec := e.bearbeiten(t, 2, "Person 2", "p2@example.org", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("Adresse nachtragen: %d", rec.Code)
	}
	if _, result := e.senden(t, 2, `"wasser"`, ""); result.Status != "tenant_unassigned" || !strings.Contains(result.Error, "keine E-Mail-Adresse erfasst") {
		t.Errorf("Rückfrage: %+v", result)
	}
	if _, result := e.senden(t, 2, `"wasser"`, `,"assign_tenant":true`); result.Status != "sent" || empfaenger(server) != "p2@example.org" {
		t.Errorf("Versand: %+v, %q", result, empfaenger(server))
	}
}

// Die Oberfläche stellt jede Rückfrage einzeln und sendet nur nach Zustimmung.
func TestRueckfragenZumPaechterInDerOberflaeche(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	mustExec(t, `UPDATE wasser SET paechter_name = NULL, paechter_adresse = NULL, paechter_email = NULL WHERE parzelle_id = 1`)
	e.wechsel(t, 3, xssPayload, "neu@example.org")
	const auswahl = `
		document.querySelectorAll = () => [{ value: 'wasser' }];
		document.getElementById('invoiceMonth').value = '3';
		document.getElementById('invoiceYear').value = '2026';
		document.getElementById('bulkParzelleSelect').selectedOptions = document.getElementById('bulkParzelleSelect').children.filter(o => ['1', '3'].includes(o.value));
		const stand = () => [...bulkVersand.ergebnisse.values()].map(e => e.status).join();`

	result := runBrowser(t, e, auswahl+`
		const ablauf = [];
		const einzeln = document.getElementById('invoiceParzelleSelect');
		confirm = () => false;
		for (const id of ['1', '3']) { einzeln.value = id; await sendSingleEmail(); }
		confirm = () => true;
		await sendBulkEmails(); ablauf.push(stand());
		await retryBulkEmails(); await resendBulkEmails(); ablauf.push(stand());
		await assignBulkEmails(); ablauf.push(stand());
		await confirmTenantBulkEmails(); ablauf.push(stand());
		await sendBulkEmails(); ablauf.push(stand());
		await confirmTenantBulkEmails(); ablauf.push(stand());
		await resendBulkEmails(); ablauf.push(stand());
		return ablauf;`, e.session, "/abrechnung")
	want := `["tenant_unassigned,tenant_changed","tenant_unassigned,tenant_changed","sent,tenant_changed","sent,sent","already_sent,tenant_changed","already_sent,already_sent","sent,sent"]`
	if got := string(result.Value); got != want {
		t.Errorf("Ablauf %s\nerwartet %s", got, want)
	}
	if got := empfaenger(server); got != "p1@example.org p3@example.org p1@example.org p3@example.org" {
		t.Errorf("Zustellungen: %s", got)
	}
	assertEntschaerft(t, result)
	pruefeText(t, "Ergebnisliste", result.allHTML(), []string{"Heutigem Pächter zuordnen und senden (1)", "An erfassten Pächter senden (1)"}, nil)

	// Einzelversand: Zuordnung und erneuter Versand sind zwei Fragen.
	mustExec(t, `UPDATE wasser SET paechter_name = NULL, paechter_adresse = NULL, paechter_email = NULL WHERE parzelle_id = 1`)
	result = runBrowser(t, e, auswahl+`
		const fragen = [];
		confirm = m => { fragen.push(m); return true; };
		document.getElementById('invoiceParzelleSelect').value = '1';
		await sendSingleEmail();
		return fragen;`, e.session, "/abrechnung")
	if got := string(result.Value); strings.Count(got, "?") != 2 || !strings.Contains(got, "fest zuordnen") || !strings.Contains(got, "wurde bereits am") {
		t.Errorf("Rückfragen: %s, Meldungen %v", got, result.Text)
	}

	// Verlauf: Pächter je Zeitraum und Zuordnen ohne Versand.
	mustExec(t, `UPDATE wasser SET paechter_name = NULL, paechter_adresse = NULL, paechter_email = NULL WHERE parzelle_id = 1`)
	result = runBrowser(t, e, `
		document.getElementById('invoiceParzelleSelect').value = '1';
		loadInvoiceHistory();
		await assignTenant(1, 3, 2026);`, e.session, "/abrechnung")
	pruefeText(t, "Verlauf", result.allHTML(), []string{"Pächter nicht erfasst", "Pächter zuordnen", "<td>Person 1</td>"}, nil)
	if len(result.Confirms) != 1 || !strings.Contains(result.Confirms[0], "Person 1") {
		t.Errorf("Rückfrage beim Zuordnen: %v", result.Confirms)
	}
}

// Bei geändertem Namen entscheidet der Benutzer, nicht die Anwendung.
func TestNamensaenderungFragtNachPaechterwechsel(t *testing.T) {
	e, _ := mailEnv(t, smtptest.Options{})
	seit := func() (s string) {
		t.Helper()
		if err := models.DB.QueryRow(`SELECT COALESCE(paechter_seit, '') FROM parzellen WHERE id = 1`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, aenderung := range []string{"", "unbekannt"} {
		rec := e.bearbeiten(t, 1, "Person Eins", "eins@example.org", aenderung)
		assertVollstaendigeSeite(t, rec, http.StatusOK)
		pruefeText(t, "Rückfrage", rec.Body.String(), []string{`value="wechsel"`, `value="korrektur"`, `value="Person Eins"`, `value="eins@example.org"`, "Bisher eingetragen: Person 1"}, nil)
	}
	if p, err := models.GetParzelleByID(1); err != nil || p.PaechterName != "Person 1" || p.Email != "p1@example.org" || seit() != "" {
		t.Errorf("ohne Antwort gespeichert: %+v, %v", p, err)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM audit_log WHERE action LIKE 'PAECHTER%'`); n != 0 {
		t.Errorf("%d Audit-Einträge ohne Änderung", n)
	}

	if rec := e.bearbeiten(t, 1, "Person Eins", "p1@example.org", "korrektur"); rec.Code != http.StatusSeeOther || seit() != "" {
		t.Errorf("Korrektur: Status %d, paechter_seit %q", rec.Code, seit())
	}
	if rec := e.bearbeiten(t, 1, "Person Eins", "eins@example.org", ""); rec.Code != http.StatusSeeOther || seit() != "" {
		t.Errorf("nur Mailadresse: Status %d, paechter_seit %q", rec.Code, seit())
	}
	if rec := e.bearbeiten(t, 1, "Person Eins", "eins@example.org", ""); rec.Code != http.StatusSeeOther {
		t.Errorf("unverändert: Status %d", rec.Code)
	}
	e.wechsel(t, 1, "Bernd Neu", "neu@example.org")
	if seit() == "" {
		t.Error("Pächterwechsel ohne Zeitpunkt")
	}

	logs, err := models.GetAuditLogs(10)
	if err != nil {
		t.Fatal(err)
	}
	var spur []string
	for _, l := range logs {
		if !strings.HasPrefix(l.Aktion, "PAECHTER") {
			continue
		}
		alt, neu := l.DatenVorher.(map[string]interface{}), l.DatenNachher.(map[string]interface{})
		spur = append(spur, fmt.Sprintf("%s %v/%v -> %v/%v", l.Aktion, alt["Name"], alt["Email"], neu["Name"], neu["Email"]))
	}
	want := "PAECHTERWECHSEL Person Eins/eins@example.org -> Bernd Neu/neu@example.org\n" +
		"PAECHTERDATEN_GEAENDERT Person Eins/p1@example.org -> Person Eins/eins@example.org\n" +
		"PAECHTERDATEN_GEAENDERT Person 1/p1@example.org -> Person Eins/p1@example.org"
	if got := strings.Join(spur, "\n"); got != want {
		t.Errorf("Audit-Spur:\n%s\nerwartet:\n%s", got, want)
	}
}

// Nach dem Pächterwechsel beginnt der Prozess von vorn, die Protokolle des
// Vorgängers bleiben mit dessen Namen abrufbar.
func TestProzessBeginntNachPaechterwechselVonVorn(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	form := func(name, aenderung string) url.Values {
		return url.Values{"nummer": {"12a"}, "groesse": {"312.5"}, "paechter_name": {name}, "kuendigung_datum": {"2026-01-31"}, "paechter_aenderung": {aenderung}}
	}
	seiten := func(schritt string, inspektionOffen bool) {
		t.Helper()
		liste := e.request(t, "/parzellen", nil, e.session).Body.String()
		if got := strings.Contains(liste, `href="/inspektion/1"`); got != inspektionOffen {
			t.Errorf("%s: Liste fordert Inspektion = %v", schritt, got)
		}
		akte := e.request(t, "/parzellen/1", nil, e.session).Body.String()
		prozess := akte[strings.Index(akte, "Prozess</h6>"):]
		haken := strings.Count(prozess[:strings.Index(prozess, "</ul>")], "fa-circle-check")
		if want := map[bool]int{true: 1, false: 4}[inspektionOffen]; haken != want {
			t.Errorf("%s: %d Schritte abgehakt, erwartet %d", schritt, haken, want)
		}
		if got := strings.Contains(akte, "Noch keine Inspektion durchgeführt"); got != inspektionOffen {
			t.Errorf("%s: Akte zeigt offene Inspektion = %v", schritt, got)
		}
	}
	seiten("vorher", false)
	if rec := e.request(t, "/parzellen/1/edit", form("Erika Mustermann", "korrektur"), e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Korrektur: %d", rec.Code)
	}
	seiten("nach Korrektur", false)
	if rec := e.request(t, "/parzellen/1/edit", form("Bernd Neu", "wechsel"), e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Wechsel: %d", rec.Code)
	}
	seiten("nach Wechsel", true)

	mail, err := services.GenerateInspektionPDFBytes(1)
	if err != nil {
		t.Fatal(err)
	}
	wertmail, err := services.GenerateWertermittlungPDFBytes(1)
	if err != nil {
		t.Fatal(err)
	}
	for ort, pdf := range map[string][]byte{"Inspektion": protokollPDF(t, "inspektion", 1).Body.Bytes(), "Inspektion Mail": mail,
		"Wertermittlung": protokollPDF(t, "wertermittlung", 1).Body.Bytes(), "Wertermittlung Mail": wertmail} {
		pruefeText(t, ort, pdfText(t, pdf), []string{"Erika Muster"}, []string{"Bernd Neu"})
	}
	akte := e.request(t, "/parzellen/1", nil, e.session).Body.String()
	pruefeText(t, "Akte", regexp.MustCompile(`(?s)id="protokollListe".*?</table>`).FindString(akte),
		[]string{"Erika Muster", "/protokoll/inspektion/1", "/protokoll/wertermittlung/1"}, []string{"Bernd Neu"})
	if body := e.request(t, "/inspektion/1", nil, e.session).Body.String(); strings.Contains(body, "Aktuelle Inspektion vom") {
		t.Error("Inspektionsformular zeigt die des Vorpächters als aktuelle")
	}
}

func TestProtokollPDFsSchreibenNamenUm(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	mustExec(t, `UPDATE parzellen SET paechter_name = 'Jürgen Yıldırım'`)
	e.request(t, "/inspektion/1", url.Values{"auflagen_erfuellt": {"true"}}, e.session)
	e.request(t, "/wertermittlung/1", wertermittlungForm(), e.session)
	for _, typ := range []string{"inspektion", "wertermittlung"} {
		id := lesefehlerZaehlen(t, map[string]string{"inspektion": `SELECT MAX(id) FROM inspektionen`, "wertermittlung": `SELECT MAX(id) FROM wertermittlungen`}[typ])
		pruefeText(t, typ, pdfText(t, protokollPDF(t, typ, id).Body.Bytes()), []string{"Jürgen Yildirim"}, nil)
	}
}

// Jede Speicherung ist ein neues Protokoll, ein doppelter Klick aber nicht.
func TestWertermittlungUeberschreibtNicht(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	vorher := ladeGespeichert(t, 1)
	anzahl := func() int { return lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wertermittlungen WHERE parzelle_id = 1`) }

	form := wertermittlungForm()
	if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusSeeOther || anzahl() != 2 {
		t.Fatalf("Status %d, %d Wertermittlungen, erwartet 2", rec.Code, anzahl())
	}
	var gesamt float64
	var details string
	if err := models.DB.QueryRow(`SELECT gesamt_wert, details FROM wertermittlungen WHERE id = 1`).Scan(&gesamt, &details); err != nil || gesamt != vorher.gesamt || details != vorher.details {
		t.Errorf("frühere Wertermittlung verändert: %.2f %s, %v", gesamt, details, err)
	}

	kennung := regexp.MustCompile(`name="formular_id"[^>]*value="([^"]{20,})"`)
	seite := func() string {
		t.Helper()
		m := kennung.FindStringSubmatch(e.request(t, "/wertermittlung/1", nil, e.session).Body.String())
		if m == nil {
			t.Fatal("Formular ohne Kennung")
		}
		return m[1]
	}
	form.Set("formular_id", seite())
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusSeeOther {
				t.Errorf("Mehrfachklick: Status %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if n := anzahl(); n != 3 {
		t.Errorf("Mehrfachklick: %d Wertermittlungen, erwartet 3", n)
	}
	// Zurück, etwas ändern, speichern: keine Eingabe geht verloren.
	form.Set("wege_flaeche", "11")
	e.request(t, "/wertermittlung/1", form, e.session)
	// Dieselben Angaben in einem neu geöffneten Formular sind gewollt.
	form.Set("formular_id", seite())
	e.request(t, "/wertermittlung/1", form, e.session)
	if n := anzahl(); n != 5 {
		t.Errorf("%d Wertermittlungen, erwartet 5", n)
	}

	akte := e.request(t, "/parzellen/1", nil, e.session).Body.String()
	for id := 1; id <= 5; id++ {
		if !strings.Contains(akte, fmt.Sprintf(`/protokoll/wertermittlung/%d"`, id)) {
			t.Errorf("Akte ohne Wertermittlung %d", id)
		}
	}
}

func TestWertermittlungKorrektur(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	// Eine vier Jahre alte Bewertung des Vorpächters mit dem Bauindex von damals.
	jahr := time.Now().Year() - 4
	mustExec(t, `UPDATE wertermittlungen SET datum = ?, laube_wert = 1, details = '{"laube":{"vorhanden":true,"bauklasse":"A4","erstellungsjahr":2010,"bauindex":40}}' WHERE id = 1`, time.Date(jahr, 5, 2, 12, 0, 0, 0, time.UTC))
	if rec := e.request(t, "/parzellen/1/edit", url.Values{"nummer": {"12a"}, "groesse": {"312.5"}, "paechter_name": {"Bernd Neu"}, "paechter_aenderung": {"wechsel"}}, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Wechsel: %d", rec.Code)
	}
	if err := (&models.Wertermittlung{ParzelleID: 2, Datum: time.Now()}).Save(); err != nil {
		t.Fatal(err)
	}

	const pfad = "/wertermittlung/1?korrektur_id=1"
	seite := e.request(t, pfad, nil, e.session)
	assertVollstaendigeSeite(t, seite, http.StatusOK)
	pruefeText(t, "Formular", seite.Body.String(), []string{"Korrektur der Wertermittlung Nr. 1", "Erika Muster", "Korrektur speichern"}, nil)

	// Browser und Server rechnen mit Jahr und Bauindex der Bewertung.
	v := browserVorschau(t, e, pfad, `laube({laube_erstellungsjahr: '2010'}); strom('ohne_beleg');`)
	form := v.formular()
	for range 2 { // doppelter Klick
		if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusSeeOther {
			t.Fatalf("Korrektur: Status %d", rec.Code)
		}
	}
	g := ladeGespeichert(t, 1)
	if want := 20 * 24 * 40 * (1 - 0.03*float64(jahr-2010-1)); !fast(g.laube, want) || !fast(v.Summen.SumA, want) {
		t.Errorf("Laube %.2f, Vorschau %.2f, erwartet %.2f", g.laube, v.Summen.SumA, want)
	}
	if want := 950 * (1 - 0.03*float64(jahr-2010)); !fast(g.baulichkeiten, want) || !fast(v.Summen.SumB+v.Summen.SumC, want) {
		t.Errorf("Strom %.2f, Vorschau %.2f, erwartet %.2f", g.baulichkeiten, v.Summen.SumB+v.Summen.SumC, want)
	}
	if lesefehlerZaehlen(t, fmt.Sprintf(`SELECT COUNT(*) FROM wertermittlungen WHERE id = 1 AND datum LIKE '%d-05-02%%' AND paechter_name = 'Erika Muster'`, jahr)) != 1 || g.id != 1 {
		t.Error("Korrektur ändert Zeitpunkt oder Pächter oder legt neu an")
	}
	var alt, neu string
	if err := models.DB.QueryRow(`SELECT old_values, new_values FROM audit_log WHERE action = 'WERTERMITTLUNG_KORRIGIERT'`).Scan(&alt, &neu); err != nil ||
		!strings.Contains(alt, `"laube_wert":1,`) || strings.Contains(neu, `"laube_wert":1,`) {
		t.Errorf("Audit: %s\n-> %s, %v", alt, neu, err)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'WERTERMITTLUNG_KORRIGIERT'`); n != 1 {
		t.Errorf("%d Audit-Einträge", n)
	}

	// Die zweite Person hat noch den alten Stand offen.
	form.Set("wege_flaeche", "33.5")
	form.Set("wege_qualitaet", "5")
	for range 2 {
		rec := e.request(t, "/wertermittlung/1", form, e.session)
		assertVollstaendigeSeite(t, rec, http.StatusOK)
		if body := rec.Body.String(); !strings.Contains(body, "inzwischen geändert") || !strings.Contains(eingabefeld(t, body, "wege_flaeche"), `value="33.5"`) {
			t.Error("veralteter Stand: Meldung oder Eingabe fehlt")
		} else if f := eingabefeld(t, body, "korrektur_version"); !strings.Contains(f, `value="1"`) {
			t.Errorf("veralteter Stand gilt nach der Meldung als aktuell: %s", f)
		}
	}
	if ladeGespeichert(t, 1) != g {
		t.Error("veraltete Korrektur hat überschrieben")
	}

	for name, id := range map[string]string{"fremde Parzelle": "2", "unbekannt": "99", "unlesbar": "x"} {
		form.Set("korrektur_id", id)
		if rec := e.request(t, "/wertermittlung/1", form, e.session); rec.Code != http.StatusNotFound {
			t.Errorf("%s: Status %d", name, rec.Code)
		}
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM wertermittlungen`); n != 2 {
		t.Errorf("%d Wertermittlungen, erwartet 2", n)
	}
}

// Fehlende Voraussetzungen sperren nicht, stehen aber überall dabei; die
// zugrunde liegende Inspektion ist verknüpft.
func TestWertermittlungHaeltVoraussetzungenFest(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	inspektionID := func(id int) (n int) {
		t.Helper()
		return lesefehlerZaehlen(t, fmt.Sprintf(`SELECT COALESCE(inspektion_id, 0) FROM wertermittlungen WHERE id = %d`, id))
	}
	speichern := func(parzelle int) int {
		t.Helper()
		if rec := e.request(t, fmt.Sprint("/wertermittlung/", parzelle), url.Values{"wasser_vorhanden": {"true"}}, e.session); rec.Code != http.StatusSeeOther {
			t.Fatalf("Speichern gesperrt: %d", rec.Code)
		}
		return ladeGespeichert(t, parzelle).id
	}
	const keineKuendigung, keineInspektion, offeneMaengel = "keine Kündigung eingetragen", "liegt keine Inspektion vor", "offene Mängel: 2"

	mustExec(t, `UPDATE parzellen SET paechter_name = 'Person 2' WHERE id = 2`)
	for _, c := range []struct {
		parzelle   int
		mit, ohne  []string
		inspektion int
	}{
		{2, []string{keineKuendigung, keineInspektion}, []string{"offene Mängel"}, 0},
		{1, []string{offeneMaengel}, []string{keineKuendigung, keineInspektion}, 1},
	} {
		formular := e.request(t, fmt.Sprint("/wertermittlung/", c.parzelle), nil, e.session).Body.String()
		id := speichern(c.parzelle)
		mail, err := services.GenerateWertermittlungPDFBytes(id)
		if err != nil {
			t.Fatal(err)
		}
		for ort, text := range map[string]string{
			"Formular": formular,
			"Akte":     e.request(t, fmt.Sprint("/parzellen/", c.parzelle), nil, e.session).Body.String(),
			"PDF":      pdfText(t, protokollPDF(t, "wertermittlung", id).Body.Bytes()),
			"Mail-PDF": pdfText(t, mail),
		} {
			for _, want := range c.mit {
				if !strings.Contains(text, want) {
					t.Errorf("Parzelle %d, %s: %q fehlt", c.parzelle, ort, want)
				}
			}
			for _, verboten := range c.ohne {
				if strings.Contains(text, verboten) {
					t.Errorf("Parzelle %d, %s: %q ohne Anlass", c.parzelle, ort, verboten)
				}
			}
		}
		if got := inspektionID(id); got != c.inspektion {
			t.Errorf("Parzelle %d: Inspektion %d, erwartet %d", c.parzelle, got, c.inspektion)
		}
	}

	// Die jüngste Inspektion zählt, und nur die des laufenden Pachtverhältnisses.
	e.request(t, "/inspektion/1", url.Values{"auflagen_erfuellt": {"true"}}, e.session)
	id := speichern(1)
	if g := ladeGespeichert(t, 1); inspektionID(id) != 2 || strings.Contains(g.details, "voraussetzungen") {
		t.Errorf("nach Mängelbeseitigung: Inspektion %d, %s", inspektionID(id), g.details)
	}
	// Die Rückfrage beim Löschen der Inspektion greift jetzt.
	if rec := lesefehlerPost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		AdminInspektionLoeschenHandler(w, mux.SetURLVars(r, map[string]string{"id": "2"}))
	}), "/protokolle/inspektionen/2/delete", url.Values{"bestaetigung": {"LOESCHEN"}}); rec.Code != http.StatusConflict {
		t.Errorf("Inspektion mit Wertermittlung ohne Rückfrage gelöscht: %d", rec.Code)
	}
	form := url.Values{"nummer": {"12a"}, "groesse": {"312.5"}, "paechter_name": {"Bernd Neu"}, "kuendigung_datum": {"2026-01-31"}, "paechter_aenderung": {"wechsel"}}
	e.request(t, "/parzellen/1/edit", form, e.session)
	if id := speichern(1); inspektionID(id) != 0 || !strings.Contains(ladeGespeichert(t, 1).details, keineInspektion) {
		t.Errorf("Inspektion des Vorpächters gilt als Voraussetzung: %d", inspektionID(id))
	}
}
