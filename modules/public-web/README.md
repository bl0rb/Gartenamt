# Public Web Module

Static public website module served by Nginx.

## Contents

- `site/`: public HTML pages
- `nginx.conf`: web server routing (template, rendered at container start)
- `certs/`: TLS certificate, not part of the repository
- `Dockerfile`: container image build

## Pflicht vor der Veröffentlichung

Die Seiten enthalten Platzhalter. Ohne diese Anpassungen darf die Webseite nicht online gehen:

| Datei | Anpassen |
|---|---|
| `site/impressum.html` | Impressum des Vereins eintragen |
| `site/datenschutz.html` | Datenschutzhinweise des Vereins eintragen |
| `site/kontakt.html` | Kontaktadresse eintragen |
| `site/index.html` | Vereinsname und Adresse der Verwaltungs-App hinter „Mitglieder-Login" |

Übrige Platzhalter findet dieser Befehl, er darf nichts mehr ausgeben:

```bash
grep -rnE "PLATZHALTER|verein\.example\.de" modules/public-web/site
```

Die Texte für Impressum und Datenschutz muss der Verein selbst verantworten, dieses Repository liefert bewusst keine Vorlage.

## Voraussetzung: TLS-Zertifikat

Nginx startet nur, wenn in `modules/public-web/certs/` beide Dateien liegen:

- `fullchain.pem`
- `privkey.pem`

Für einen Test auf dem eigenen Rechner genügt ein selbstsigniertes Zertifikat:

```bash
openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=localhost" \
  -keyout modules/public-web/certs/privkey.pem \
  -out modules/public-web/certs/fullchain.pem
```

## Local Docker Build

```bash
docker build -t kleingarten-public-web ./modules/public-web
```

## Run

```bash
docker run --rm -p 8081:80 -p 8443:443 \
  -v "$PWD/modules/public-web/certs:/etc/nginx/certs:ro" \
  -e PUBLIC_HTTPS_PORT=8443 \
  kleingarten-public-web
```

Danach ist die Seite unter `https://localhost:8443` erreichbar, `http://localhost:8081` leitet dorthin um.

`PUBLIC_HTTPS_PORT` ist der HTTPS-Port, den Besucher benutzen (Default im Image: `443`, in `docker-compose.modular.yml`: `8443`). Bildet ein Router oder Proxy den öffentlichen Port 443 auf 8443 ab, gehört `PUBLIC_HTTPS_PORT=443` in die `.env` neben der Compose-Datei. Nur mit `443` sendet Nginx auch den HSTS-Header, weil dieser für alle Ports des Hostnamens gilt.

Die Content-Security-Policy in `nginx.conf` erlaubt Bilder, Schriften und CSS vom eigenen Server, aber keine Skripte und keine fremden Quellen. Wer die Seiten entsprechend erweitert, muss sie dort anpassen.
