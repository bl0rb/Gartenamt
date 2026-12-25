package models

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// Ein Bestand mit Schema-Version 6 wird gehoben, ohne dass ein Vorgang
// ungefragt dem heutigen Pächter zufällt.
func TestMigrationPaechterbezug(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v6.db")
	alle := migrations
	t.Cleanup(func() { migrations = alle })
	migrations = alle[:6]
	db, err := InitDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := SchemaVersion(); v != 6 {
		t.Fatalf("Ausgangsbestand hat Version %d", v)
	}
	for _, stmt := range []string{
		`INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, email, paechter_adress, kuendigung_datum) VALUES (1, 'A1', 100, 'KGV', 'Heute', 'heute@example.org', 'Weg 1', '2025-01-01')`,
		`INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 3, 2025, 4.5, 12.3)`,
		`INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 3, 2025, 80, 31.2)`,
		`INSERT INTO inspektionen (id, parzelle_id, datum, maengel, auflagen_erfuellt) VALUES (1, 1, '2025-02-01', '[]', 1)`,
		`INSERT INTO wertermittlungen (id, parzelle_id, datum, gesamt_wert, details) VALUES (1, 1, '2025-02-02', 99, '{}'), (2, 1, '2025-02-03', 98, '{}')`,
	} {
		lesefehlerExec(t, stmt)
	}
	db.Close()
	migrations = alle

	for _, lauf := range []string{"erstes Öffnen", "zweites Öffnen"} {
		db, err := InitDB(path)
		if err != nil {
			t.Fatalf("%s: %v", lauf, err)
		}
		if v := SchemaVersion(); v != len(alle) {
			t.Errorf("%s: Version %d", lauf, v)
		}
		for _, tabelle := range []string{"wasser", "strom", "inspektionen", "wertermittlungen"} {
			var gesamt, ohne int
			if err := DB.QueryRow(`SELECT COUNT(*), COUNT(*) - COUNT(COALESCE(paechter_name, paechter_adresse, paechter_email)) FROM `+tabelle).Scan(&gesamt, &ohne); err != nil || gesamt == 0 || ohne != gesamt {
				t.Errorf("%s: %s hat %d Vorgänge, davon %d ohne Pächter (%v)", lauf, tabelle, gesamt, ohne, err)
			}
		}
		p, err := GetParzelleByID(1)
		if err != nil || p.PaechterSeit != nil || p.PaechterName != "Heute" {
			t.Errorf("%s: %+v, %v", lauf, p, err)
		}
		if w, err := GetWasserByParzelle(1); err != nil || len(w) != 1 || w[0].Paechter.Anzeige() != PaechterNichtErfasst || w[0].Kosten != 12.3 {
			t.Errorf("%s: %+v, %v", lauf, w, err)
		}
		if w, err := GetWertermittlungByID(1); err != nil || w.Paechter != nil || w.Version != 1 || w.GesamtWert != 99 {
			t.Errorf("%s: %+v, %v", lauf, w, err)
		}
		// Ohne erfassten Wechsel zählt der Bestand wie bisher.
		if ids, err := GetParzellenIDsMitInspektion(); err != nil || !ids[1] {
			t.Errorf("%s: Inspektion zählt nicht mehr (%v)", lauf, err)
		}
		if ids, err := GetParzellenIDsMitWertermittlung(); err != nil || !ids[1] {
			t.Errorf("%s: Wertermittlung zählt nicht mehr (%v)", lauf, err)
		}
		if ok, err := HatRechnungshistorie(1); err != nil || !ok {
			t.Errorf("%s: Ablesungen zählen nicht mehr (%v)", lauf, err)
		}
		db.Close()
	}
}

func TestVorgaengeZaehlenAbPaechterwechsel(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	vorher := time.Now().Add(-48 * time.Hour)
	p := &Parzelle{Nummer: "1", PaechterName: "Alt", KuendigungDatum: &vorher}
	leer := &Parzelle{Nummer: "2"}
	for _, x := range []*Parzelle{p, leer} {
		if err := x.Save(); err != nil {
			t.Fatal(err)
		}
	}
	vorgaenge := func(datum time.Time, monat int) {
		t.Helper()
		frist := datum.AddDate(0, 0, -2)
		for _, x := range []interface{ Save() error }{
			&Inspektion{ParzelleID: 1, Datum: datum, Frist: &frist, Maengel: VordefinierteManagel[:1]},
			&Inspektion{ParzelleID: 1, Datum: datum.Add(-time.Minute), AuflagenErfuellt: true},
			&Wasser{ParzelleID: 1, Monat: monat, Jahr: datum.Year()},
		} {
			if err := x.Save(); err != nil {
				t.Fatal(err)
			}
		}
		lesefehlerExec(t, `UPDATE wasser SET erstellt_am = ? WHERE monat = ?`, datum, monat)
	}
	vorgaenge(vorher, 1)
	if (&Wertermittlung{ParzelleID: 1, Datum: vorher}).Save() != nil {
		t.Fatal("Wertermittlung nicht gespeichert")
	}

	pruefe := func(schritt string, zaehlt bool, bedarf DashboardHandlungsbedarf) {
		t.Helper()
		inspektion, err1 := GetParzellenIDsMitInspektion()
		wertermittlung, err2 := GetParzellenIDsMitWertermittlung()
		rechnung, err3 := HatRechnungshistorie(1)
		h, err4 := GetDashboardHandlungsbedarf()
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			t.Fatal(err)
		}
		if inspektion[1] != zaehlt || wertermittlung[1] != zaehlt || rechnung != zaehlt {
			t.Errorf("%s: Inspektion %v, Wertermittlung %v, Abrechnung %v", schritt, inspektion[1], wertermittlung[1], rechnung)
		}
		if h != bedarf {
			t.Errorf("%s: Handlungsbedarf %+v, erwartet %+v", schritt, h, bedarf)
		}
	}
	pruefe("ohne Wechsel", true, DashboardHandlungsbedarf{FristenUeberschritten: 1, Gesamt: 1})
	jetzt := time.Now().Add(-24 * time.Hour)
	p.PaechterSeit = &jetzt
	if err := p.Save(); err != nil {
		t.Fatal(err)
	}
	pruefe("nach dem Wechsel", false, DashboardHandlungsbedarf{GekuendigtOhneInspektion: 1, Gesamt: 1})
	vorgaenge(time.Now().Add(-2*time.Hour), 2)
	if h, err := GetDashboardHandlungsbedarf(); err != nil || h.InspektionenOhneWertermittlung != 1 {
		t.Errorf("Wertermittlung des Vorpächters verdeckt die fehlende neue: %+v, %v", h, err)
	}
	if err := (&Wertermittlung{ParzelleID: 1, Datum: time.Now()}).Save(); err != nil {
		t.Fatal(err)
	}
	pruefe("neue Vorgänge", true, DashboardHandlungsbedarf{FristenUeberschritten: 1, Gesamt: 1})

	// Offene Rechnungen: Ablesungen des Vorpächters zählen nicht für den neuen.
	p.KuendigungDatum = nil
	for _, c := range []struct {
		seit *time.Time
		want int
	}{{nil, 0}, {&jetzt, 1}} {
		lesefehlerExec(t, `UPDATE wasser SET jahr = ?, erstellt_am = ?`, time.Now().Year(), vorher)
		if p.PaechterSeit = c.seit; p.Save() != nil {
			t.Fatal("Parzelle nicht gespeichert")
		}
		if s, err := GetDashboardStats(); err != nil || s.OffeneRechnungen != c.want {
			t.Errorf("offene Rechnungen %d, erwartet %d (%v)", s.OffeneRechnungen, c.want, err)
		}
	}

	// Ohne Pächter wird nichts erfasst, auch kein leerer Name.
	frei := &Wasser{ParzelleID: 2, Monat: 1, Jahr: 2026}
	if err := frei.Save(); err != nil {
		t.Fatal(err)
	}
	if w, err := GetWasserByID(frei.ID); err != nil || w.Paechter != nil {
		t.Errorf("freie Parzelle: %+v, %v", w, err)
	}
}

// Mehrere Wertermittlungen: Die Parzellenübersicht nennt den jüngsten Wert,
// nicht den höchsten, und ein veralteter Stand überschreibt nichts.
func TestWertermittlungenStehenNebeneinander(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	lesefehlerExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 1, 'KGV')`)
	alt := &Wertermittlung{ParzelleID: 1, Datum: time.Now().AddDate(-4, 0, 0), LaubeWert: 9000}
	neu := &Wertermittlung{ParzelleID: 1, Datum: time.Now(), LaubeWert: 100, Vorgang: "x"}
	for _, w := range []*Wertermittlung{alt, neu} {
		if err := w.Save(); err != nil {
			t.Fatal(err)
		}
	}
	if stats, err := GetAllParzellenMitStatistiken(); err != nil || stats[0].AnzahlWertermittlungen != 2 || stats[0].GesamtWert != 100 {
		t.Errorf("Übersicht: %+v, %v", stats, err)
	}

	erster, err := GetWertermittlungByID(alt.ID)
	if err != nil {
		t.Fatal(err)
	}
	zweiter := *erster
	if erster.LaubeWert = 8000; erster.Save() != nil {
		t.Fatal("Korrektur nicht gespeichert")
	}
	zweiter.LaubeWert = 1
	if err := zweiter.Save(); !errors.Is(err, ErrWertermittlungVeraltet) {
		t.Errorf("veraltete Korrektur: %v", err)
	}
	fremd := *erster
	fremd.ParzelleID = 2
	if err := fremd.Save(); !errors.Is(err, ErrWertermittlungVeraltet) {
		t.Errorf("fremde Parzelle: %v", err)
	}
	if err := (&Wertermittlung{ParzelleID: 1, Vorgang: "x"}).Save(); err == nil {
		t.Error("derselbe Vorgang zweimal gespeichert")
	}
	if w, err := GetWertermittlungByID(alt.ID); err != nil || w.LaubeWert != 8000 || w.Version != 2 {
		t.Errorf("gespeichert: %+v, %v", w, err)
	}
}
