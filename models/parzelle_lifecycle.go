package models

import "time"

// parzelle_lifecycle.go bündelt Abfragen zum Lebenszyklus einer Parzelle
// (Pachtvertrag -> Kündigung -> Inspektion -> Wertermittlung -> Abrechnung).
// Eigentümer-Entscheidung 26.08.2026: Dieser Lebenszyklus ist der zentrale
// Workflow der Vereinsverwaltung - die Parzellenliste (Spalte "Nächste
// Aktion") und die Parzellen-Akte (Karte "Prozess") leiten daraus jeweils den
// nächsten Schritt ab. Für die Liste reicht dafür je eine Query für alle
// Parzellen (statt einer Abfrage pro Zeile / N+1).

// Es zählen nur Vorgänge des laufenden Pachtverhältnisses: Nach einem
// Pächterwechsel beginnt der Prozess von vorn (siehe abPaechterwechsel).

// GetParzellenIDsMitInspektion liefert die IDs aller Parzellen, für die
// mindestens eine Inspektion des laufenden Pachtverhältnisses vorliegt.
func GetParzellenIDsMitInspektion() (map[int]bool, error) {
	rows, err := DB.Query(`SELECT DISTINCT i.parzelle_id FROM inspektionen i
		JOIN parzellen p ON p.id = i.parzelle_id WHERE ` + abPaechterwechsel("i.datum"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make(map[int]bool)
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// GetParzellenIDsMitWertermittlung liefert die IDs aller Parzellen, für die
// mindestens eine Wertermittlung vorliegt (siehe GetParzellenIDsMitInspektion).
func GetParzellenIDsMitWertermittlung() (map[int]bool, error) {
	rows, err := DB.Query(`SELECT DISTINCT w.parzelle_id FROM wertermittlungen w
		JOIN parzellen p ON p.id = w.parzelle_id WHERE ` + abPaechterwechsel("w.datum"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make(map[int]bool)
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// HatRechnungshistorie prüft für eine einzelne Parzelle (die Prozess-
// Checkliste der Akte in parzelle_detail.html), ob mindestens ein Wasser-
// oder Stromeintrag des laufenden Pachtverhältnisses existiert. Anders als GetWasserByParzelle/
// GetStromByParzelle müssen die Datensätze dafür nicht geladen werden - die
// Existenzfrage genügt.
func HatRechnungshistorie(parzelleID int) (bool, error) {
	var exists bool
	err := DB.QueryRow(`
		SELECT EXISTS(
			SELECT 1 FROM wasser v JOIN parzellen p ON p.id = v.parzelle_id WHERE p.id = ?1 AND `+abPaechterwechsel("v.erstellt_am")+`
			UNION
			SELECT 1 FROM strom v JOIN parzellen p ON p.id = v.parzelle_id WHERE p.id = ?1 AND `+abPaechterwechsel("v.erstellt_am")+`
		)
	`, parzelleID).Scan(&exists)
	return exists, err
}

// ProtokollEintrag ist eine Zeile der Protokollliste in der Akte.
type ProtokollEintrag struct {
	Typ      string // "inspektion" | "wertermittlung", wie in /protokoll/{typ}/{id}
	ID       int
	Datum    time.Time
	Paechter *PaechterStand
}

// GetProtokolleByParzelleID liefert alle Inspektionen und Wertermittlungen einer
// Parzelle, auch die früherer Pächter, neueste zuerst.
func GetProtokolleByParzelleID(parzelleID int) ([]ProtokollEintrag, error) {
	rows, err := DB.Query(`
		SELECT datum, 'inspektion' AS typ, id, paechter_name, paechter_adresse, paechter_email
		FROM inspektionen WHERE parzelle_id = ?1
		UNION ALL
		SELECT datum, 'wertermittlung' AS typ, id, paechter_name, paechter_adresse, paechter_email
		FROM wertermittlungen WHERE parzelle_id = ?1
		ORDER BY datum DESC, id DESC
	`, parzelleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var protokolle []ProtokollEintrag
	for rows.Next() {
		var e ProtokollEintrag
		var paechter paechterSpalten
		if err := rows.Scan(&e.Datum, &e.Typ, &e.ID, &paechter.name, &paechter.adresse, &paechter.email); err != nil {
			return nil, err
		}
		e.Paechter = paechter.stand()
		protokolle = append(protokolle, e)
	}
	return protokolle, rows.Err()
}
