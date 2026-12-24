package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// safeRedirectPath ist der Schutz gegen den offenen Redirect nach dem Login:
// ein Link auf die echte Anwendung, der nach der Anmeldung auf eine fremde
// Seite weiterleitet, ist ein bequemer Phishing-Baustein.
func TestSafeRedirectPath(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"interner Pfad", "/parzellen", "/parzellen"},
		{"interner Pfad mit Query", "/admin/users?success=x", "/admin/users?success=x"},
		{"leer", "", ""},
		{"absolute URL", "https://angreifer.tld", ""},
		{"absolute URL ohne Schema", "//angreifer.tld", ""},
		{"Backslash-Variante", "/\\angreifer.tld", ""},
		{"relativer Pfad ohne Slash", "parzellen", ""},
		{"Zeilenumbruch im Ziel", "/parzellen\r\nSet-Cookie: a=b", ""},
		{"Schleife auf die Loginseite", "/login?redirect=/admin", ""},
		{"kodierter Doppel-Slash", "/%2f%2fangreifer.tld", ""},
		{"kodierter Backslash", "/%5c%5cangreifer.tld", ""},
		{"Tabulator roh", "/\t/angreifer.tld", ""},
		// http.Redirect bereinigt den Pfad vor dem Senden. Geprüft werden muss
		// deshalb das Ergebnis, nicht die Eingabe.
		{"Backslash hinter Punktsegment", "/./\\angreifer.tld", ""},
		{"Backslash hinter Rücksprung", "/x/../\\angreifer.tld", ""},
		{"kodierter Backslash hinter Punktsegment", "/./%5Cangreifer.tld", ""},
		{"Backslash weiter hinten", "/x/\\angreifer.tld", ""},
		{"Doppel-Slash hinter Punktsegment", "/.//angreifer.tld", "/angreifer.tld"},
		{"Loginseite hinter Punktsegment", "/./login", ""},
		{"ungültige Kodierung", "/%zz", ""},
		{"Query bleibt unverändert", "/abrechnung/export?parzelle_ids=1%2C2&pfad=a/../b", "/abrechnung/export?parzelle_ids=1%2C2&pfad=a/../b"},
		{"login nur im Query", "/admin/audit-log?suche=login", "/admin/audit-log?suche=login"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := safeRedirectPath(c.input); got != c.want {
				t.Errorf("safeRedirectPath(%q) = %q, erwartet %q", c.input, got, c.want)
			}

			// Was der Browser tatsächlich bekommt, muss dem geprüften Wert entsprechen.
			if got := safeRedirectPath(c.input); got != "" {
				rec := httptest.NewRecorder()
				http.Redirect(rec, httptest.NewRequest(http.MethodPost, "/login", nil), got, http.StatusSeeOther)
				if location := rec.Header().Get("Location"); location != c.want {
					t.Errorf("Location = %q, erwartet %q", location, c.want)
				}
			}
		})
	}
}
