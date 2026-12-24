package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
	"github.com/bl0rb/gartenamt/services/smtptest"
)

// postJSON schickt einen JSON-Körper als angemeldeter Admin.
func (e *testEnv) postJSON(ctx context.Context, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: "session_id", Value: e.session.ID})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func TestAblesungPrueftEingaben(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	for _, art := range []string{"wasser", "strom"} {
		for name, body := range map[string]string{
			"leer":              `{}`,
			"Jahr fehlt":        `{"monat":2,"jahr":null,"verbrauch":1,"kosten":1}`,
			"Kosten fehlen":     `{"monat":2,"jahr":2025,"verbrauch":1,"kosten":null}`,
			"Verbrauch fehlt":   `{"monat":2,"jahr":2025,"kosten":1}`,
			"Monat 0":           `{"monat":0,"jahr":2025,"verbrauch":1,"kosten":1}`,
			"Monat 13":          `{"monat":13,"jahr":2025,"verbrauch":1,"kosten":1}`,
			"Jahr 25":           `{"monat":2,"jahr":25,"verbrauch":1,"kosten":1}`,
			"Jahr 20255":        `{"monat":2,"jahr":20255,"verbrauch":1,"kosten":1}`,
			"Kosten negativ":    `{"monat":2,"jahr":2025,"verbrauch":1,"kosten":-0.01}`,
			"Verbrauch negativ": `{"monat":2,"jahr":2025,"verbrauch":-1,"kosten":1}`,
			"unendlich":         `{"monat":2,"jahr":2025,"verbrauch":1e999,"kosten":1}`,
		} {
			t.Run(art+" "+name, func(t *testing.T) {
				rec := e.postJSON(t.Context(), "/parzellen/2/"+art, body)
				if rec.Code != http.StatusBadRequest {
					t.Errorf("Status %d: %s", rec.Code, rec.Body)
				}
			})
		}
		if n := lesefehlerZaehlen(t, "SELECT COUNT(*) FROM "+art+" WHERE parzelle_id = 2"); n != 0 {
			t.Errorf("%s: %d ungültige Ablesungen gespeichert", art, n)
		}

		// Eine mitgeschickte id darf keinen fremden Eintrag umhängen.
		rec := e.postJSON(t.Context(), "/parzellen/2/"+art, `{"id":1,"monat":2,"jahr":2025,"verbrauch":0,"kosten":0}`)
		if rec.Code != http.StatusCreated {
			t.Errorf("%s: gültige Ablesung abgelehnt: %d %s", art, rec.Code, rec.Body)
		}
		if n := lesefehlerZaehlen(t, "SELECT parzelle_id FROM "+art+" WHERE id = 1"); n != 1 {
			t.Errorf("%s: Eintrag 1 gehört jetzt Parzelle %d", art, n)
		}
	}
}

func TestAblesungFormularBehaeltJahr(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	for art, save := range map[string]string{"wasser": "saveWasser", "strom": "saveStrom"} {
		result := runBrowser(t, e, strings.NewReplacer("ART", art, "SAVE", save).Replace(`
			currentParzelleId = '2';
			const form = document.getElementById('ARTForm'), jahr = document.getElementById('ART_jahr');
			form.reset = () => { jahr.value = ''; };
			jahr.value = '2024';
			document.getElementById('ART_monat').value = '1';
			document.getElementById('ART_verbrauch').value = '1';
			document.getElementById('ART_kosten').value = '1';

			form.reportValidity = () => false; // Browser meldet eine Lücke im Formular
			SAVE();
			const offenNachAblehnung = document.getElementById('message').textContent;
			form.reportValidity = () => true;
			SAVE();
			while (!document.getElementById('message').textContent) await fetch('/login');
			return [offenNachAblehnung, jahr.value];`), e.session, "/abrechnung")
		if got := string(result.Value); got != `["","2024"]` {
			t.Errorf("%s: %s, Meldungen %v", art, got, result.Text)
		}
		if n := lesefehlerZaehlen(t, "SELECT COUNT(*) FROM "+art+" WHERE parzelle_id = 2 AND jahr = 2024"); n != 1 {
			t.Errorf("%s: %d Einträge", art, n)
		}
	}
}

// Beim Anlegen wie beim Ändern darf das eingegebene Passwort nicht zurückkommen.
func TestEinstellungenLiefernPasswortNichtZurueck(t *testing.T) {
	e := newTestEnv(t)
	for _, schritt := range []string{"anlegen", "ändern"} {
		rec := e.postJSON(t.Context(), "/admin/organization-settings", `{"name":"KGV","smtp_password":"Geheim-1","imap_password":"Geheim-2","smtp_tls_mode":"starttls"}`)
		var org models.OrganizationSettings
		if err := json.Unmarshal(rec.Body.Bytes(), &org); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", schritt, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "Geheim") {
			t.Errorf("%s: Passwort in der Antwort", schritt)
		}
		if !org.SMTPConfigured || !org.IMAPConfigured {
			t.Errorf("%s: Passwörter gelten als nicht gespeichert", schritt)
		}
	}
	if org, err := models.GetOrganizationSettingsWithSecrets(); err != nil || org.SMTPPassword != "Geheim-1" || org.IMAPPassword != "Geheim-2" {
		t.Errorf("gespeicherte Passwörter falsch: %v", err)
	}

	if rec := e.postJSON(t.Context(), "/admin/organization-settings", `{"name":"KGV","smtp_tls_mode":"none"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unbekannter Sicherheitsmodus: Status %d", rec.Code)
	}
	if org, _ := models.GetOrganizationSettings(); org.SMTPTLSMode != "starttls" {
		t.Errorf("Sicherheitsmodus = %q", org.SMTPTLSMode)
	}
}

func TestGeleerteAdresseVerschwindetVonRechnung(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)
	form := url.Values{"nummer": {"12a"}, "groesse": {"300"}, "paechter_name": {"Neue Pächterin"}, "paechter_aenderung": {"wechsel"}}
	if rec := e.request(t, "/parzellen/1/edit", form, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Speichern: %d", rec.Code)
	}
	p, err := models.GetParzelleByID(1)
	if err != nil || p.PaechterAdress != "" {
		t.Errorf("Rechnungsadresse = %q, %v", p.PaechterAdress, err)
	}
	if body := e.request(t, "/parzellen/1", nil, e.session).Body.String(); strings.Contains(body, "Am Weg") {
		t.Error("Akte zeigt die Anschrift des Vorpächters")
	}
}

// mailEnv ist die Anwendung samt Mailserver. Die Parzellen 1 und 3 haben
// Ablesungen für 03/2026 und eine Mailadresse, 2 hat keine Adresse, 4 keine Ablesung.
func mailEnv(t *testing.T, opts smtptest.Options) (*testEnv, *smtptest.Server) {
	t.Helper()
	server := smtptest.Start(t, opts)
	original := mailService
	mailService = &services.EmailService{DialTimeout: original.DialTimeout, SessionTimeout: original.SessionTimeout, RootCAs: server.RootCAs}
	t.Cleanup(func() { mailService = original })

	e := newTestEnv(t)
	settings := models.OrganizationSettings{Name: "KGV", SMTPHost: "127.0.0.1", SMTPPort: server.Port, SMTPTLSMode: "starttls", SMTPFromAddr: "kasse@verein.example"}
	if err := settings.Save(); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 4; id++ {
		p := models.Parzelle{Nummer: fmt.Sprint("A", id), PaechterName: fmt.Sprint("Person ", id), Email: fmt.Sprintf("p%d@example.org", id)}
		if id == 2 {
			p.Email = ""
		}
		if err := p.Save(); err != nil {
			t.Fatal(err)
		}
		if id != 4 {
			if err := (&models.Wasser{ParzelleID: id, Monat: 3, Jahr: 2026, Verbrauch: 1, Kosten: 2}).Save(); err != nil {
				t.Fatal(err)
			}
		}
	}
	return e, server
}

func empfaenger(server *smtptest.Server) string {
	var to []string
	for _, message := range server.Messages() {
		to = append(to, message.To)
	}
	return strings.Join(to, " ")
}

const sammelversand = `{"parzelle_ids":[%s],"month":3,"year":2026,"subject":"Rechnung","message":"Text","attachment_types":["wasser"%s]}`

func (e *testEnv) sammelversand(t *testing.T, ids, zusatz string) (results []parzelleEmailResult) {
	t.Helper()
	rec := e.postJSON(t.Context(), "/abrechnung/emails/send-bulk", strings.Replace(fmt.Sprintf(sammelversand, ids, ""), "}", zusatz+"}", 1))
	var antwort struct{ Results []parzelleEmailResult }
	if err := json.Unmarshal(rec.Body.Bytes(), &antwort); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("Sammelversand: %d %s", rec.Code, rec.Body)
	}
	return antwort.Results
}

func stati(results []parzelleEmailResult) string {
	var s []string
	for _, r := range results {
		s = append(s, r.Status)
	}
	return strings.Join(s, " ")
}

func TestSammelversandErkenntBereitsVersendete(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{Reject: "p3@example.org"})

	results := e.sammelversand(t, "1,2,3,4", "")
	if got := stati(results); got != "sent failed failed failed" {
		t.Fatalf("erster Lauf: %+v", results)
	}
	for i, want := range []string{"", "Keine E-Mail-Adresse", "Postfach unbekannt", "keine Wasserrechnung für 03/2026"} {
		if !strings.Contains(results[i].Error, want) {
			t.Errorf("Fehlertext %q, erwartet %q", results[i].Error, want)
		}
	}

	results = e.sammelversand(t, "1,3", "")
	if got := stati(results); got != "already_sent failed" || !strings.Contains(results[0].Error, "Wasserrechnung für 03/2026 wurde bereits am") {
		t.Errorf("zweiter Lauf: %+v", results)
	}
	// Eine der Rechnungen genügt, auch wenn die Auswahl der Anhänge abweicht.
	einzeln := `{"month":3,"year":2026,"subject":"Anders","attachment_types":["info","wasser"]}`
	if rec := e.postJSON(t.Context(), "/parzellen/1/email/send", einzeln); rec.Code != http.StatusConflict {
		t.Errorf("Einzelversand: %d %s", rec.Code, rec.Body)
	}
	if got := empfaenger(server); got != "p1@example.org" {
		t.Errorf("Zustellungen: %s", got)
	}
	if got := stati(e.sammelversand(t, "1", `,"resend":true`)); got != "sent" || empfaenger(server) != "p1@example.org p1@example.org" {
		t.Errorf("bestätigter erneuter Versand: %s", got)
	}

	// Anderer Zeitraum und abweichende Infos sind keine Wiederholung.
	if err := (&models.Wasser{ParzelleID: 1, Monat: 4, Jahr: 2026}).Save(); err != nil {
		t.Fatal(err)
	}
	info := `{"month":3,"year":2026,"subject":"Info","message":"%s","attachment_types":["info"]}`
	for i, c := range []struct {
		body string
		want int
	}{
		{strings.Replace(einzeln, `"month":3`, `"month":4`, 1), http.StatusOK},
		{fmt.Sprintf(info, "a"), http.StatusOK}, {fmt.Sprintf(info, "b"), http.StatusOK}, {fmt.Sprintf(info, "a"), http.StatusConflict},
	} {
		if rec := e.postJSON(t.Context(), "/parzellen/1/email/send", c.body); rec.Code != c.want {
			t.Errorf("Fall %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

func TestSammelversandEndetMitDerAnfrage(t *testing.T) {
	ctx, abbrechen := context.WithCancel(t.Context())
	e, server := mailEnv(t, smtptest.Options{OnMessage: func(string, []byte) { abbrechen() }})
	e.postJSON(ctx, "/abrechnung/emails/send-bulk", fmt.Sprintf(sammelversand, "1,3", ""))

	// Die laufende Mail wird abgeschlossen und protokolliert, die nächste nicht begonnen.
	if got := empfaenger(server); got != "p1@example.org" {
		t.Errorf("Zustellungen: %s", got)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM email_logs WHERE status = 'sent' AND monat = 3 AND jahr = 2026`); n != 1 {
		t.Errorf("%d Mails als gesendet protokolliert", n)
	}
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM email_logs`); n != 1 {
		t.Errorf("%d Einträge im Mailverlauf", n)
	}
}

func TestGleichzeitigerVersandSendetEinmal(t *testing.T) {
	uebertragen, weiter := make(chan struct{}, 2), make(chan struct{})
	e, server := mailEnv(t, smtptest.Options{OnMessage: func(string, []byte) { uebertragen <- struct{}{}; <-weiter }})

	fertig := make(chan struct{})
	go func() {
		defer close(fertig)
		e.postJSON(context.Background(), "/abrechnung/emails/send-bulk", fmt.Sprintf(sammelversand, "1", ""))
	}()
	<-uebertragen
	zweiter := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		zweiter <- e.postJSON(context.Background(), "/abrechnung/emails/send-bulk", fmt.Sprintf(sammelversand, "1", ""))
	}()
	select {
	case rec := <-zweiter:
		if !strings.Contains(rec.Body.String(), "läuft bereits") {
			t.Errorf("Antwort: %s", rec.Body)
		}
	case <-uebertragen:
		t.Error("dieselbe Rechnung wird gleichzeitig ein zweites Mal gesendet")
	}
	close(weiter)
	<-fertig
	if n := len(server.Messages()); n != 1 {
		t.Errorf("%d Zustellungen", n)
	}
}

func TestVersandausgangImMailverlauf(t *testing.T) {
	t.Run("Annahme nicht bestätigt", func(t *testing.T) {
		e, _ := mailEnv(t, smtptest.Options{DropAfterData: true})
		if got := stati(e.sammelversand(t, "1", "")); got != "unconfirmed" {
			t.Errorf("Status = %s", got)
		}
		// Eine Wiederholung könnte doppelt zustellen und braucht eine Bestätigung.
		if got := stati(e.sammelversand(t, "1", "")); got != "already_sent" {
			t.Errorf("Wiederholung: %s", got)
		}
	})

	t.Run("Protokoll scheitert", func(t *testing.T) {
		e, server := mailEnv(t, smtptest.Options{DropOnQuit: true})
		lesefehlerExec(t, "CREATE TRIGGER sperre BEFORE INSERT ON email_logs BEGIN SELECT RAISE(ABORT, 'gesperrt'); END")

		if r := e.sammelversand(t, "1", "")[0]; r.Status != "sent" || !strings.Contains(r.Warning, "nicht im Mailverlauf") {
			t.Errorf("Rechnung: %+v", r)
		}
		rec := e.postJSON(t.Context(), "/parzellen/3/email/info", `{"subject":"Verwarnung","message":"Text"}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "nicht im Mailverlauf") {
			t.Errorf("Verwarnung: %d %s", rec.Code, rec.Body)
		}
		if got := empfaenger(server); got != "p1@example.org p3@example.org" {
			t.Errorf("Zustellungen: %s", got)
		}
	})
}

// Der ganze Weg in der Oberfläche: Teilausfall, dauerhafte Ergebnisliste,
// Wiederholung nur der Fehlgeschlagenen, bestätigter erneuter Versand.
func TestSammelversandOberflaeche(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	if _, err := models.DB.Exec(`UPDATE parzellen SET paechter_name = ? WHERE id = 2`, xssPayload); err != nil {
		t.Fatal(err)
	}

	result := runBrowser(t, e, `
		document.querySelectorAll = () => [{ value: 'wasser' }];
		document.getElementById('invoiceMonth').value = '3';
		document.getElementById('invoiceYear').value = '2026';
		const knopf = document.getElementById('sendBulkButton'), einzeln = document.getElementById('sendSingleButton');
		const pakete = [], gesperrt = [], original = fetchJSON;
		fetchJSON = (url, options) => {
			pakete.push(JSON.parse(options.body).parzelle_ids.join());
			gesperrt.push(knopf.disabled && einzeln.disabled);
			sendBulkEmails(); // zweiter Klick während des Laufs
			return original(url, options);
		};
		document.getElementById('bulkParzelleSelect').selectedOptions = document.getElementById('bulkParzelleSelect').children;
		await sendBulkEmails();
		const erster = [...bulkVersand.ergebnisse.values()].map(e => e.status).join();
		await retryBulkEmails();
		confirm = () => false;
		await resendBulkEmails();
		confirm = () => true;
		bulkVersand.ergebnisse.set(1, { label: 'A1', status: 'already_sent' });
		await resendBulkEmails();
		return { pakete, erster, gesperrt: gesperrt.every(Boolean), frei: !knopf.disabled && !einzeln.disabled };`, e.session, "/abrechnung")

	want := `{"pakete":["1,2,3","4","2,4","1"],"erster":"sent,failed,sent,failed","gesperrt":true,"frei":true}`
	if got := string(result.Value); got != want {
		t.Errorf("Ablauf %s\nerwartet %s", got, want)
	}
	if got := empfaenger(server); got != "p1@example.org p3@example.org p1@example.org" {
		t.Errorf("Zustellungen: %s", got)
	}
	assertEntschaerft(t, result)
	liste := slices.DeleteFunc(result.HTML, func(h struct {
		ID   string `json:"id"`
		HTML string `json:"html"`
	}) bool {
		return h.ID != "bulkResult"
	})
	letzte := liste[len(liste)-1].HTML
	for _, text := range []string{"2 von 4 E-Mails für 03/2026", "Keine E-Mail-Adresse für Parzelle hinterlegt", "keine Wasserrechnung für 03/2026 vorhanden", "Fehlgeschlagene wiederholen (2)", "alert-warning"} {
		if !strings.Contains(letzte, text) {
			t.Errorf("Ergebnisliste ohne %q: %s", text, letzte)
		}
	}
}

func TestSammelversandNachVerbindungsabbruch(t *testing.T) {
	e, _ := mailEnv(t, smtptest.Options{})
	result := runBrowser(t, e, `
		document.querySelectorAll = () => [{ value: 'wasser' }];
		document.getElementById('invoiceMonth').value = '3';
		document.getElementById('invoiceYear').value = '2026';
		document.getElementById('bulkParzelleSelect').selectedOptions = document.getElementById('bulkParzelleSelect').children;
		fetchJSON = () => Promise.reject(new Error('Netz weg'));
		await sendBulkEmails();
		return [...bulkVersand.ergebnisse.values()].map(e => e.status).join();`, e.session, "/abrechnung")
	if got := string(result.Value); got != `"unknown,unknown,unknown,pending"` {
		t.Errorf("Stand nach Abbruch: %s", got)
	}
	if html := result.allHTML(); !strings.Contains(html, "Netz weg") || !strings.Contains(html, "Fehlgeschlagene wiederholen (4)") {
		t.Errorf("Ergebnisliste: %s", html)
	}
}

func TestEinzelversandFragtVorWiederholung(t *testing.T) {
	e, server := mailEnv(t, smtptest.Options{})
	result := runBrowser(t, e, `
		document.querySelectorAll = () => [{ value: 'wasser' }];
		document.getElementById('invoiceMonth').value = '3';
		document.getElementById('invoiceYear').value = '2026';
		document.getElementById('invoiceParzelleSelect').value = '1';
		await sendSingleEmail();
		const fragen = [];
		confirm = m => { fragen.push(m); return fragen.length > 1; };
		await sendSingleEmail();
		await sendSingleEmail();
		return fragen;`, e.session, "/abrechnung")
	if got := string(result.Value); strings.Count(got, "wurde bereits am") != 2 {
		t.Errorf("Rückfragen: %s, Meldungen %v", got, result.Text)
	}
	if n := len(server.Messages()); n != 2 {
		t.Errorf("%d Zustellungen, erwartet 2", n)
	}
}
