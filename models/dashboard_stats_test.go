package models

import (
	"path/filepath"
	"testing"
	"time"
)

// Eine Nachbegehung ist eine neue Inspektion. Die überschrittene Frist der
// älteren ist damit erledigt und darf nicht dauerhaft mitzählen.
func TestFristenZaehlenNurJuengsteInspektion(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	lesefehlerExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 1, 'KGV'), (2, 'A2', 1, 'KGV'), (3, 'A3', 1, 'KGV')`)

	abgelaufen, kuenftig := time.Now().AddDate(0, 0, -10), time.Now().AddDate(0, 1, 0)
	begehung := time.Now().AddDate(0, -2, 0)
	pruefe := func(schritt string, want int, inspektionen ...Inspektion) {
		t.Helper()
		for _, i := range inspektionen {
			if err := i.Save(); err != nil {
				t.Fatal(err)
			}
		}
		h, err := GetDashboardHandlungsbedarf()
		if err != nil || h.FristenUeberschritten != want {
			t.Errorf("%s: %d überschrittene Fristen, erwartet %d (%v)", schritt, h.FristenUeberschritten, want, err)
		}
	}
	pruefe("drei offene", 3,
		Inspektion{ParzelleID: 1, Datum: begehung, Frist: &abgelaufen},
		Inspektion{ParzelleID: 2, Datum: begehung, Frist: &abgelaufen},
		Inspektion{ParzelleID: 3, Datum: begehung, Frist: &abgelaufen})
	pruefe("Nachbegehung ohne Mängel", 2, Inspektion{ParzelleID: 1, Datum: time.Now(), AuflagenErfuellt: true})
	pruefe("Nachbegehung mit neuer Frist", 1, Inspektion{ParzelleID: 2, Datum: time.Now(), Frist: &kuenftig})
	pruefe("am selben Zeitpunkt entscheidet die spätere Erfassung", 0, Inspektion{ParzelleID: 3, Datum: begehung, AuflagenErfuellt: true})
	pruefe("Nachbegehung wieder überschritten", 1, Inspektion{ParzelleID: 1, Datum: time.Now().Add(time.Minute), Frist: &abgelaufen})

	if i, err := GetInspektionByParzelleID(3); err != nil || !i.AuflagenErfuellt {
		t.Errorf("aktuelle Inspektion = %+v, %v", i, err)
	}
}

func TestBerechneLaubeWert(t *testing.T) {
	jahr := time.Now().Year()
	const grundwert = 20 * 24 * 44.3
	for _, c := range []struct {
		name    string
		laube   LaubeDetails
		prozent float64
	}{
		{"im Baujahr", LaubeDetails{Erstellungsjahr: jahr, AbschreibungProzent: 3}, 100},
		{"Folgejahr", LaubeDetails{Erstellungsjahr: jahr - 1, AbschreibungProzent: 3}, 100},
		{"erstes Abschreibungsjahr", LaubeDetails{Erstellungsjahr: jahr - 2, AbschreibungProzent: 3}, 97},
		{"Holz kurz vor dem Mindestwert", LaubeDetails{Erstellungsjahr: jahr - 29, AbschreibungProzent: 3}, 16},
		{"Holz am Mindestwert", LaubeDetails{Erstellungsjahr: jahr - 30, AbschreibungProzent: 3}, 15},
		{"Stein 20 Jahre", LaubeDetails{Erstellungsjahr: jahr - 21, AbschreibungProzent: 2}, 60},
		{"Stein sehr alt", LaubeDetails{Erstellungsjahr: jahr - 90, AbschreibungProzent: 2}, 15},
		{"manuell 10 %", LaubeDetails{ManuellEingegeben: true, RestwertProzent: 10}, 10},
		{"manuell 0 %", LaubeDetails{ManuellEingegeben: true}, 0},
	} {
		c.laube.HerstellungswertProQM, c.laube.Grundflaeche = 20, 24
		got := (&Wertermittlung{}).BerechneLaubeWert(c.laube, 44.3)
		if want := grundwert * c.prozent / 100; got < want-0.005 || got > want+0.005 {
			t.Errorf("%s: %.2f, erwartet %.2f", c.name, got, want)
		}
	}
}
