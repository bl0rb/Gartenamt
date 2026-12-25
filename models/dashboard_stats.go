package models

import "time"

// DashboardAktivitaet ist ein Eintrag im "Letzte Aktivitäten"-Block des
// Dashboards - siehe GetLetzteAktivitaeten.
type DashboardAktivitaet struct {
	Typ            string // "inspektion" | "wertermittlung" | "parzelle"
	Zeit           time.Time
	ParzelleID     int
	ParzelleNummer string
}

// Ereignis liefert den Anzeigetext für den Aktivitätstyp.
func (a DashboardAktivitaet) Ereignis() string {
	switch a.Typ {
	case "inspektion":
		return "Inspektion durchgeführt"
	case "wertermittlung":
		return "Wertermittlung durchgeführt"
	case "parzelle":
		return "Parzelle angelegt"
	default:
		return "Ereignis"
	}
}

// IconClass liefert die FontAwesome-Klasse für den Aktivitätstyp.
func (a DashboardAktivitaet) IconClass() string {
	switch a.Typ {
	case "inspektion":
		return "fa-clipboard-check"
	case "wertermittlung":
		return "fa-calculator"
	case "parzelle":
		return "fa-map"
	default:
		return "fa-circle"
	}
}

// GetLetzteAktivitaeten lädt die letzten Ereignisse für den dritten
// Dashboard-Block ("Letzte Aktivitäten", nach Handlungsbedarf und
// Kennzahlen). Analog zu GetDashboardHandlungsbedarf per UNION über die
// erstellt_am-Spalten der beteiligten Tabellen, absteigend sortiert. Einträge
// ohne erstellt_am lassen sich zeitlich nicht einordnen und bleiben außen vor.
func GetLetzteAktivitaeten(limit int) ([]DashboardAktivitaet, error) {
	var aktivitaeten []DashboardAktivitaet

	rows, err := DB.Query(`
		SELECT 'inspektion' AS typ, i.erstellt_am AS zeit, i.parzelle_id AS parzelle_id, p.nummer AS nummer
		FROM inspektionen i
		JOIN parzellen p ON p.id = i.parzelle_id
		WHERE i.erstellt_am IS NOT NULL
		UNION ALL
		SELECT 'wertermittlung' AS typ, w.erstellt_am AS zeit, w.parzelle_id AS parzelle_id, p.nummer AS nummer
		FROM wertermittlungen w
		JOIN parzellen p ON p.id = w.parzelle_id
		WHERE w.erstellt_am IS NOT NULL
		UNION ALL
		SELECT 'parzelle' AS typ, p.erstellt_am AS zeit, p.id AS parzelle_id, p.nummer AS nummer
		FROM parzellen p
		WHERE p.erstellt_am IS NOT NULL
		ORDER BY zeit DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var a DashboardAktivitaet
		if err := rows.Scan(&a.Typ, &a.Zeit, &a.ParzelleID, &a.ParzelleNummer); err != nil {
			return nil, err
		}
		aktivitaeten = append(aktivitaeten, a)
	}

	return aktivitaeten, rows.Err()
}

// DashboardHandlungsbedarf fasst die "Handlungsbedarf"-Kennzahlen für das
// Dashboard (/dashboard) zusammen. Es werden ausschließlich Zustände gezählt,
// die sich direkt aus vorhandenen Modellfeldern ableiten lassen (keine neuen
// Fachkonzepte):
//   - überschrittene Inspektionsfristen (frist < heute, auflagen_erfuellt = 0);
//     es zählt nur die jüngste Inspektion je Parzelle, weil eine Nachbegehung
//     als neue Inspektion gespeichert wird und die ältere Frist ablöst
//   - gekündigte Parzellen ohne jede Inspektion
//   - abgeschlossene Inspektionen (auflagen_erfuellt = 1), deren Parzelle noch
//     keine Wertermittlung hat
//
// Vorgänge aus der Zeit vor dem letzten Pächterwechsel zählen nicht mit.
type DashboardHandlungsbedarf struct {
	FristenUeberschritten          int
	GekuendigtOhneInspektion       int
	InspektionenOhneWertermittlung int
	Gesamt                         int
}

// GetDashboardHandlungsbedarf lädt die Handlungsbedarf-Kennzahlen für den
// obersten Block des Dashboards.
func GetDashboardHandlungsbedarf() (DashboardHandlungsbedarf, error) {
	var h DashboardHandlungsbedarf

	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM inspektionen i JOIN parzellen p ON p.id = i.parzelle_id
		WHERE i.frist IS NOT NULL AND i.frist < date('now') AND i.auflagen_erfuellt = 0 AND ` + abPaechterwechsel("i.datum") + `
		AND NOT EXISTS (SELECT 1 FROM inspektionen j WHERE j.parzelle_id = i.parzelle_id
			AND (j.datum > i.datum OR (j.datum = i.datum AND j.id > i.id)))
	`).Scan(&h.FristenUeberschritten); err != nil {
		return DashboardHandlungsbedarf{}, err
	}

	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM parzellen p
		WHERE p.kuendigung_datum IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM inspektionen i WHERE i.parzelle_id = p.id AND ` + abPaechterwechsel("i.datum") + `)
	`).Scan(&h.GekuendigtOhneInspektion); err != nil {
		return DashboardHandlungsbedarf{}, err
	}

	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM inspektionen i JOIN parzellen p ON p.id = i.parzelle_id
		WHERE i.auflagen_erfuellt = 1 AND ` + abPaechterwechsel("i.datum") + `
		AND NOT EXISTS (SELECT 1 FROM wertermittlungen w WHERE w.parzelle_id = p.id AND ` + abPaechterwechsel("w.datum") + `)
	`).Scan(&h.InspektionenOhneWertermittlung); err != nil {
		return DashboardHandlungsbedarf{}, err
	}

	h.Gesamt = h.FristenUeberschritten + h.GekuendigtOhneInspektion + h.InspektionenOhneWertermittlung
	return h, nil
}

// DashboardStats fasst die Kennzahlen-Kacheln des Dashboards zusammen.
type DashboardStats struct {
	AnzahlParzellen    int
	AnzahlPaechter     int
	OffeneKuendigungen int
	OffeneRechnungen   int
}

// GetDashboardStats lädt die Kennzahlen für die Dashboard-Kacheln.
//
// "Offene Rechnungen" zählt besetzte, nicht gekündigte Parzellen (ein Pächter
// ist eingetragen, kuendigung_datum ist leer), für die im laufenden
// Kalenderjahr noch keine einzige Wasser- oder Stromerfassung vorliegt - es
// gibt in den Daten keinen eigenständigen "Rechnung erstellt/bezahlt"-Status,
// darum ist das Fehlen jeder Verbrauchserfassung im laufenden Jahr die
// ehrlichste verfügbare Näherung für "hier steht noch eine Abrechnung aus".
// Ablesungen des vorigen Pächters zählen dabei nicht.
func GetDashboardStats() (DashboardStats, error) {
	var s DashboardStats

	if err := DB.QueryRow(`SELECT COUNT(*) FROM parzellen`).Scan(&s.AnzahlParzellen); err != nil {
		return DashboardStats{}, err
	}

	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM parzellen
		WHERE paechter_name IS NOT NULL AND paechter_name != ''
	`).Scan(&s.AnzahlPaechter); err != nil {
		return DashboardStats{}, err
	}

	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM parzellen WHERE kuendigung_datum IS NOT NULL
	`).Scan(&s.OffeneKuendigungen); err != nil {
		return DashboardStats{}, err
	}

	jahr := time.Now().Year()
	if err := DB.QueryRow(`
		SELECT COUNT(*) FROM parzellen p
		WHERE p.kuendigung_datum IS NULL
		AND p.paechter_name IS NOT NULL AND p.paechter_name != ''
		AND NOT EXISTS (SELECT 1 FROM wasser w WHERE w.parzelle_id = p.id AND w.jahr = ? AND `+abPaechterwechsel("w.erstellt_am")+`)
		AND NOT EXISTS (SELECT 1 FROM strom st WHERE st.parzelle_id = p.id AND st.jahr = ? AND `+abPaechterwechsel("st.erstellt_am")+`)
	`, jahr, jahr).Scan(&s.OffeneRechnungen); err != nil {
		return DashboardStats{}, err
	}

	return s, nil
}
