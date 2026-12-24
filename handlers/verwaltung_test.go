package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bl0rb/gartenamt/models"
)

// auditText fasst die Einträge einer Aktion samt gespeicherter Daten zusammen.
func auditText(t *testing.T, aktion string) string {
	t.Helper()
	var sb strings.Builder
	for _, eintrag := range auditEintraege(t, aktion) {
		davor, _ := json.Marshal(eintrag.DatenVorher)
		danach, _ := json.Marshal(eintrag.DatenNachher)
		fmt.Fprintf(&sb, "%s|%s|%s|%s\n", eintrag.Benutzer, eintrag.Beschreibung, davor, danach)
	}
	return sb.String()
}

func assertEnthaelt(t *testing.T, was, text string, teile ...string) {
	t.Helper()
	for _, teil := range teile {
		if !strings.Contains(text, teil) {
			t.Errorf("%s: %q fehlt in %q", was, teil, text)
		}
	}
}

func obstForm(name, preis string) url.Values {
	return url.Values{"name": {name}, "kategorie": {"E1"}, "einheit": {"Stück"}, "standardpreis": {preis}, "max_anzahl": {"9"}}
}

// Ein gelöschter Eintrag belegt seinen Namen unsichtbar. Beim erneuten Anlegen
// gelten die neuen Werte, beim Umbenennen macht er Platz.
func TestGeloeschteStammdatenGebenNamenFrei(t *testing.T) {
	e := newTestEnv(t)
	apfel := zaehle(t, models.DB, `SELECT id FROM obstarten WHERE name = 'Apfel'`)
	birne := zaehle(t, models.DB, `SELECT id FROM obstarten WHERE name = 'Birne'`)
	loeschen := func(pfad string) {
		t.Helper()
		if rec := e.request(t, pfad, url.Values{}, e.session); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: Status %d", pfad, rec.Code)
		}
	}
	speichern := func(pfad string, form url.Values) {
		t.Helper()
		if rec := e.request(t, pfad, form, e.session); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s %v: Status %d %s", pfad, form, rec.Code, rec.Body)
		}
	}

	loeschen(fmt.Sprintf("/admin/obstarten/%d/delete", apfel))
	speichern("/admin/obstarten", obstForm("Apfel", "33,50"))
	if o, err := models.GetObstartByID(apfel); err != nil || !o.Aktiv || o.Standardpreis != 33.5 || o.MaxAnzahl != 9 {
		t.Errorf("reaktivierte Obstart: %+v, %v", o, err)
	}
	assertEnthaelt(t, "Audit", auditText(t, "OBSTART_REAKTIVIERT"), "Apfel", "standardpreis: 25 → 33.5")

	loeschen(fmt.Sprintf("/admin/obstarten/%d/delete", apfel))
	umbenennen := obstForm("Apfel", "20")
	umbenennen.Set("id", fmt.Sprint(birne))
	speichern("/admin/obstarten", umbenennen)
	if o, err := models.GetObstartByID(birne); err != nil || o.Name != "Apfel" {
		t.Errorf("Umbenennen auf einen gelöschten Namen: %+v, %v", o, err)
	}

	// Ein aktiver Eintrag bleibt ein Konflikt und wird nicht überschrieben.
	for _, form := range []url.Values{obstForm("Apfel", "99"), {"id": {"3"}, "name": {"Apfel"}, "kategorie": {"E1"}, "einheit": {"Stück"}, "standardpreis": {"99"}, "max_anzahl": {"1"}}} {
		rec := e.request(t, "/admin/obstarten", form, e.session)
		assertVollstaendigeSeite(t, rec, http.StatusOK)
		assertEnthaelt(t, "Namenskonflikt", rec.Body.String(), "bereits vorhanden", "alert-danger")
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM obstarten WHERE standardpreis = 99`); n != 0 {
		t.Error("aktiver Eintrag wurde überschrieben")
	}

	zier := zaehle(t, models.DB, `SELECT id FROM zieranpflanzungen WHERE name = 'Rasenflächen'`)
	loeschen(fmt.Sprintf("/admin/zieranpflanzungen/%d/delete", zier))
	speichern("/admin/zieranpflanzungen", url.Values{"name": {"Rasenflächen"}, "kategorie": {"F8"}, "preis_pro_qm": {"0,75"}})
	if z, err := models.GetZieranpflanzungByID(zier); err != nil || !z.Aktiv || z.PreisProQM != 0.75 {
		t.Errorf("reaktivierte Zieranpflanzung: %+v, %v", z, err)
	}
}

// Wer Preise, Bankverbindung, Mailzugang oder Ablesungen ändert, steht mit
// altem und neuem Wert im Audit-Log.
func TestAenderungenStehenImAuditLog(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 100, 'KGV')`)
	post := func(pfad string, form url.Values) {
		t.Helper()
		if rec := e.request(t, pfad, form, e.session); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: Status %d", pfad, rec.Code)
		}
	}
	postJSON := func(pfad, body string) string {
		t.Helper()
		rec := e.postJSON(t.Context(), pfad, body)
		if rec.Code >= 300 {
			t.Fatalf("%s: Status %d %s", pfad, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}

	post("/admin/obstarten", obstForm("Quitte", "10"))
	quitte := zaehle(t, models.DB, `SELECT id FROM obstarten WHERE name = 'Quitte'`)
	aendern := obstForm("Quitte", "12,5")
	aendern.Set("id", fmt.Sprint(quitte))
	post("/admin/obstarten", aendern)
	post(fmt.Sprintf("/admin/obstarten/%d/delete", quitte), url.Values{})
	zier := url.Values{"id": {"1"}, "name": {"Ziersträucher"}, "kategorie": {"F1"}, "preis_pro_qm": {"4,20"}}
	post("/admin/zieranpflanzungen", zier)
	post("/admin/zieranpflanzungen/1/delete", url.Values{})
	post("/admin/bauindex", url.Values{"jahr": {"2026"}, "bauindex": {"45"}})
	post("/admin/bauindex/2026/delete", url.Values{})

	postJSON("/admin/organization-settings", `{"name":"KGV","iban":"DE11","smtp_password":"Geheim-1"}`)
	postJSON("/admin/organization-settings", `{"name":"KGV","iban":"DE22","smtp_host":"mail.example.org","imap_password":"Geheim-2"}`)
	postJSON("/parzellen/1/wasser", `{"monat":3,"jahr":2025,"verbrauch":4.5,"kosten":12.3}`)
	postJSON("/parzellen/1/strom", `{"monat":4,"jahr":2025,"verbrauch":80,"kosten":31.2}`)
	postJSON("/wasser/1/delete", "")
	postJSON("/strom/1/delete", "")

	for aktion, teile := range map[string][]string{
		"OBSTART_ANGELEGT":          {"Quitte"},
		"OBSTART_GEAENDERT":         {"standardpreis: 10 → 12.5", `"standardpreis":10`, `"standardpreis":12.5`},
		"OBSTART_GELOESCHT":         {"Quitte", `"standardpreis":12.5`},
		"ZIERANPFLANZUNG_GEAENDERT": {"preis_pro_qm: 4 → 4.2"},
		"ZIERANPFLANZUNG_GELOESCHT": {"Ziersträucher"},
		"BAUINDEX_GEAENDERT":        {"bauindex: 44.3 → 45"},
		"BAUINDEX_GELOESCHT":        {"2026", "45"},
		"EINSTELLUNGEN_GEAENDERT":   {"iban: DE11 → DE22", "smtp_host: (leer) → mail.example.org", "SMTP-Passwort neu gesetzt", "IMAP-Passwort neu gesetzt", `"iban":"DE11"`},
		"WASSER_ANGELEGT":           {"03/2025", "12.30 €"},
		"WASSER_GELOESCHT":          {"03/2025", `"kosten":12.3`},
		"STROM_ANGELEGT":            {"04/2025", "31.20 €"},
		"STROM_GELOESCHT":           {"04/2025", `"kosten":31.2`},
	} {
		assertEnthaelt(t, aktion, auditText(t, aktion), append(teile, "chefin|")...)
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM audit_log WHERE COALESCE(description,'')||COALESCE(old_values,'')||COALESCE(new_values,'') LIKE '%Geheim%'`); n != 0 {
		t.Error("Passwort im Audit-Log")
	}

	// Eine bereits gelöschte Ablesung gibt es nicht noch einmal.
	if rec := e.postJSON(t.Context(), "/wasser/1/delete", ""); rec.Code != http.StatusNotFound {
		t.Errorf("zweites Löschen: Status %d", rec.Code)
	}
	if n := len(auditEintraege(t, "WASSER_GELOESCHT")); n != 1 {
		t.Errorf("%d Einträge für eine Löschung", n)
	}
}

// Mit einer Parzelle verschwinden Abrechnungsdaten endgültig. Dialog und
// Audit-Log müssen sie nennen.
func TestParzelleLoeschenNenntAbrechnungsdaten(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 100, 'KGV'), (2, 'A2', 100, 'KGV')`)
	sitzungExec(t, `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 1, 2024, 1, 10.5), (1, 2, 2024, 1, 20), (2, 1, 2024, 1, 7)`)
	sitzungExec(t, `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 1, 2024, 1, 5.25)`)

	result := runBrowser(t, nacheinander(e), `
		const knopf = page => [...document.querySelectorAll('button')].map(b => b.attrs.onclick || '').find(s => s.includes('confirmDeleteParzelle(' + page));
		document.getElementById('delete-confirmation').value = 'LOESCHEN';
		window.bootstrap = bootstrap = { Modal: class { show() {} } };
		eval(knopf(' 1 ') || knopf('1'));
		return document.getElementById('delete-confirmation').value;`, e.session, "/admin/parzellenstruktur")
	assertEnthaelt(t, "Dialog", result.allHTML(), "2 Wassereintrag", "1 Stromeintrag")
	if len(result.Errors) > 0 || string(result.Value) != `""` {
		t.Errorf("Bestätigung %s, Skriptfehler %v", result.Value, result.Errors)
	}

	if rec := e.request(t, "/admin/parzellenstruktur/1/delete", url.Values{"bestaetigung": {"LOESCHEN"}}, e.session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Löschen: Status %d", rec.Code)
	}
	assertEnthaelt(t, "Audit", auditText(t, "PARZELLE_GELOESCHT"), "A1", "2 Wassereinträgen (Kosten 30.50 €)", "1 Stromeinträgen (Kosten 5.25 €)", `"wasser_kosten":30.5`)
	if n := zaehle(t, models.DB, `SELECT (SELECT COUNT(*) FROM wasser) * 10 + (SELECT COUNT(*) FROM strom)`); n != 10 {
		t.Errorf("verbleibende Abrechnungsdaten: %d", n)
	}
	if rec := e.request(t, "/admin/parzellenstruktur/1/delete", url.Values{"bestaetigung": {"LOESCHEN"}}, e.session); rec.Code != http.StatusNotFound {
		t.Errorf("zweites Löschen: Status %d", rec.Code)
	}
}

// Nur verknüpfte Wertermittlungen gehen mit der Inspektion, und das ohne den
// früheren Umweg über ein "Erzwingen", das es in der Oberfläche nicht gab.
func TestInspektionLoeschenMitWertermittlungen(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 100, 'KGV')`)
	sitzungExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum, maengel) VALUES (1, 1, '2024-01-01', '[]'), (2, 1, '2024-02-01', '[]')`)
	sitzungExec(t, `INSERT INTO wertermittlungen (id, parzelle_id, inspektion_id, datum, gesamt_wert, details) VALUES
		(1, 1, 1, '2024-01-02', 1000.5, '{}'), (2, 1, NULL, '2024-02-02', 3000, '{}')`)

	texte := runBrowser(t, nacheinander(e), `
		window.bootstrap = bootstrap = { Modal: class { show() {} } };
		for (const b of document.querySelectorAll('button')) if ((b.attrs.onclick || '').startsWith('confirmDeleteInspektion')) eval(b.attrs.onclick);`,
		e.session, "/protokolle")
	assertEnthaelt(t, "Dialog", strings.Join(texte.Text, "\n"), "1 mit dieser Inspektion verknüpfte", "keine Wertermittlung verknüpft")

	// Das Formular sendet die im Dialog genannte Zahl mit.
	gesendet := runBrowser(t, nacheinander(e), `
		window.bootstrap = bootstrap = { Modal: class { show() {} } };
		const neu = document.createElement; let form;
		document.createElement = tag => { const el = neu.call(document, tag); if (tag === 'form') { form = el; el.submit = () => {}; } return el; };
		confirmDeleteInspektion(1, '12a', 1); executeInspektionLoesung();
		return form.children.map(c => c.name + '=' + c.value).join('&');`, e.session, "/protokolle")
	if got := string(gesendet.Value); got != `"bestaetigung=LOESCHEN&wertermittlungen=1"` {
		t.Errorf("Formular sendet %s, Fehler %v", got, gesendet.Errors)
	}

	// Kündigte der Dialog keine oder eine andere Zahl an, geht nichts verloren.
	for _, anzahl := range []string{"", "0", "2"} {
		rec := e.request(t, "/protokolle/inspektionen/1/delete", url.Values{"bestaetigung": {"LOESCHEN"}, "wertermittlungen": {anzahl}}, e.session)
		if n := zaehle(t, models.DB, `SELECT (SELECT COUNT(*) FROM inspektionen WHERE id = 1) * 10 + (SELECT COUNT(*) FROM wertermittlungen)`); rec.Code != http.StatusConflict || n != 12 {
			t.Errorf("Ankündigung %q: Status %d, Bestand %d", anzahl, rec.Code, n)
		}
	}

	loeschen := func(id, wertermittlungen int) {
		t.Helper()
		if rec := e.request(t, fmt.Sprintf("/protokolle/inspektionen/%d/delete", id), url.Values{"bestaetigung": {"LOESCHEN"}, "wertermittlungen": {fmt.Sprint(wertermittlungen)}}, e.session); rec.Code != http.StatusSeeOther {
			t.Errorf("Inspektion %d: Status %d %s", id, rec.Code, rec.Body)
		}
	}
	// Scheitert die Inspektion, bleibt auch die Wertermittlung.
	sitzungExec(t, `CREATE TRIGGER sperre BEFORE DELETE ON inspektionen BEGIN SELECT RAISE(ABORT, 'gesperrt'); END`)
	if rec := e.request(t, "/protokolle/inspektionen/1/delete", url.Values{"bestaetigung": {"LOESCHEN"}, "wertermittlungen": {"1"}}, e.session); rec.Code != http.StatusInternalServerError {
		t.Errorf("gesperrt: Status %d", rec.Code)
	}
	if n := zaehle(t, models.DB, `SELECT COUNT(*) FROM wertermittlungen`); n != 2 {
		t.Errorf("Wertermittlung trotz Fehler gelöscht, %d übrig", n)
	}
	sitzungExec(t, `DROP TRIGGER sperre`)

	loeschen(1, 1)
	loeschen(2, 0)
	if n := zaehle(t, models.DB, `SELECT COUNT(*) * 10 + MAX(id) FROM wertermittlungen`); n != 12 {
		t.Errorf("verbleibende Wertermittlungen: %d", n)
	}
	assertEnthaelt(t, "Audit", auditText(t, "INSPEKTION_GELOESCHT"), "1 verknüpften Wertermittlungen (Summe 1000.50 €)", `"gesamt_wert":1000.5`)
}

// Letzte Aktivität ist die jüngste aus Inspektion und Wertermittlung, der
// Gesamtwert der der jüngsten Wertermittlung.
func TestParzellenstrukturZeigtLetztenStand(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 100, 'KGV')`)
	for _, w := range []struct {
		datum string
		wert  float64
	}{{"2024-01-02 10:11:12.123456789+01:00", 5000}, {"2025-03-04 10:11:12+01:00", 3000}} {
		sitzungExec(t, `INSERT INTO wertermittlungen (parzelle_id, datum, gesamt_wert, details) VALUES (1, ?, ?, '{}')`, w.datum, w.wert)
	}
	sitzungExec(t, `INSERT INTO inspektionen (parzelle_id, datum, maengel) VALUES (1, '2025-06-07', '[]')`)

	body := e.request(t, "/admin/parzellenstruktur", nil, e.session).Body.String()
	assertEnthaelt(t, "Übersicht", body, "07.06.25", "3000.00 €")
	if strings.Contains(body, "5000.00") {
		t.Error("Übersicht zeigt den höchsten statt des letzten Werts")
	}
}

// Zähler und Bestätigung gelten für einen bestimmten Schlüssel. Nach einem
// Umzug ohne Schlüsseldatei muss sich der neue sichern lassen.
func TestSchluesselstatusGiltNurFuerDenHinterlegtenSchluessel(t *testing.T) {
	e := newTestEnv(t)
	anzeigen := func() string {
		return e.request(t, "/admin/system-info", url.Values{"action": {"reveal_backup_key"}}, e.session).Body.String()
	}
	sitzungExec(t, `INSERT INTO app_security_state (id, key_reveal_count, key_acknowledged) VALUES (1, 3, 1)`)
	if !strings.Contains(anzeigen(), "bereits dreimal") {
		t.Error("Anzeigelimit greift nicht")
	}
	sitzungExec(t, `INSERT INTO audit_log (username, action, new_values) VALUES ('frueher', 'BACKUP_SCHLUESSEL_ANGEZEIGT', '{"anzeigen_verbleibend":0,"fingerprint":"0011223344556677"}')`)

	seite := e.request(t, "/admin/system-info", nil, e.session).Body.String()
	assertEnthaelt(t, "Hinweis", seite, "0011223344556677", "3 von 3")
	for i := range 3 {
		if seite := anzeigen(); !strings.Contains(seite, "<code style=") || !strings.Contains(seite, fmt.Sprintf("%d von 3", 2-i)) {
			t.Errorf("Anzeige %d des neuen Schlüssels verweigert", i+1)
		}
	}
	if strings.Contains(anzeigen(), "<code style=") {
		t.Error("vierte Anzeige erlaubt")
	}

	if rec := e.request(t, "/admin/system-info", url.Values{"action": {"ack_backup_key"}}, e.session); rec.Code != http.StatusSeeOther {
		t.Errorf("Bestätigen: Status %d", rec.Code)
	}
	state, err := models.GetBackupKeyState()
	if err != nil || !state.Acknowledged || state.RevealsRemaining != 0 || state.PreviousFingerprint != "" {
		t.Errorf("Stand: %+v, %v", state, err)
	}
	assertEnthaelt(t, "Audit", auditText(t, "BACKUP_SCHLUESSEL_GESICHERT"), state.Fingerprint, "chefin")

	// Ein technischer Fehler ist kein erreichtes Limit, und ohne Audit-Eintrag
	// gibt es keine Anzeige.
	sitzungExec(t, `UPDATE app_security_state SET key_reveal_count = 0`)
	sitzungExec(t, `CREATE TRIGGER sperre BEFORE INSERT ON audit_log WHEN NEW.action = 'BACKUP_SCHLUESSEL_ANGEZEIGT' BEGIN SELECT RAISE(ABORT, 'gesperrt'); END`)
	seite = anzeigen()
	if strings.Contains(seite, "<code style=") || strings.Contains(seite, "dreimal") || !strings.Contains(seite, "fehlgeschlagen") {
		t.Error("Datenbankfehler gilt als Anzeigelimit oder zeigt den Schlüssel")
	}
	if n := zaehle(t, models.DB, `SELECT key_reveal_count FROM app_security_state`); n != 0 {
		t.Errorf("Zähler trotz Fehler erhöht: %d", n)
	}
}
