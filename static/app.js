// Gemeinsame Helfer für die Skripte der Seiten, eingebunden in layout.html.

// escapeHtml maskiert einen Wert für den Einsatz in HTML-Zeichenketten
// (innerHTML, insertAdjacentHTML), als Inhalt wie als Attributwert. html/template
// maskiert nur, was der Server rendert - Werte aus fetch-Antworten müssen hier
// durch. Wo möglich, ist textContent die einfachere Wahl.
function escapeHtml(v) {
    return String(v ?? '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
}

// fetchJSON liefert die JSON-Antwort einer erfolgreichen Anfrage und wirft sonst
// einen Error mit anzeigbarer Meldung. "Accept: application/json" sorgt dafür,
// dass eine abgelaufene Sitzung als 401 ankommt und nicht als Weiterleitung auf
// die Login-Seite, die wie ein Erfolg aussähe. War die Ablehnung selbst JSON, hängt
// sie als error.data am Error.
async function fetchJSON(url, options = {}) {
    const response = await fetch(url, {
        ...options,
        headers: { 'Accept': 'application/json', ...options.headers }
    });
    const text = await response.text();

    let data;
    try {
        data = JSON.parse(text);
    } catch (e) {
        data = undefined;
    }

    if (response.status === 401) {
        throw new Error('Ihre Sitzung ist abgelaufen. Bitte melden Sie sich erneut an.');
    }
    if (!response.ok) {
        if (data && data.error) {
            throw Object.assign(new Error(data.error), { data });
        }
        // Klartext stammt aus http.Error; ganze HTML-Fehlerseiten sind keine Meldung.
        const istKlartext = (response.headers.get('Content-Type') || '').startsWith('text/plain');
        throw new Error(istKlartext && text.trim() ? text.trim() : `Die Anfrage wurde abgelehnt (HTTP ${response.status}).`);
    }
    if (data === undefined) {
        throw new Error('Der Server hat unerwartet geantwortet.');
    }
    return data;
}
