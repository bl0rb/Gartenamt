# Sicherheitsrichtlinie / Security Policy

## Sicherheitslücke melden

Bitte melde Sicherheitslücken **nicht** über öffentliche GitHub-Issues.

Nutze stattdessen [GitHub Security Advisories](https://github.com/bl0rb/Gartenamt/security/advisories/new) („Report a vulnerability"), damit die Lücke vertraulich gemeldet und behoben werden kann, bevor sie öffentlich wird.

Bitte gib an:

- Betroffene Version bzw. Commit
- Schritte zur Reproduktion
- Mögliche Auswirkungen

## Unterstützte Versionen

Sicherheitskorrekturen erfolgen auf dem `main`-Branch. Es werden keine älteren Release-Stände gepflegt — bitte immer die aktuelle Version einsetzen.

## Hinweise zum Betrieb

- Die App ist für den Betrieb im **lokalen Vereinsnetz** gedacht. Wer sie über das Internet erreichbar macht, sollte einen Reverse-Proxy mit echtem TLS-Zertifikat vorschalten und `TRUSTED_PROXY_IPS` konfigurieren (siehe unten).
- Das beim ersten Start generierte Admin-Passwort nach dem ersten Login ändern.
- Regelmäßige verschlüsselte Backups anlegen (Admin → Backup) und den Backup-Schlüssel sicher verwahren.
- Der Desktop-Modus nimmt nur Anfragen an `localhost`, `127.0.0.1` und `[::1]` an. Im Server-Modus prüft die App den angesprochenen Hostnamen nicht, weil sie dort unter NAS-Adresse, Rechnername oder Proxy-Namen erreichbar sein muss. Wer das einschränken will, lässt im Reverse-Proxy nur den eigenen Namen zu und sperrt den direkten Zugriff auf Port 8080.

### Betrieb hinter einem Reverse-Proxy

Der Proxy muss zwei Angaben weiterreichen:

- **`Host`** unverändert, einschließlich eines abweichenden Ports. Die App vergleicht ihn bei jedem Formular mit der Herkunft der Anfrage. Fehlt er, scheitert schon die Anmeldung mit „Zugriff verweigert … (Cross-Origin)"; das Log nennt dann beide Werte.
- **`X-Forwarded-For`** mit der Adresse des Clients, überschrieben oder angehängt. Ausgewertet wird der Header nur, wenn die Adresse des Proxys in `TRUSTED_PROXY_IPS` steht, und dann von rechts: die erste Adresse, die kein vertrauenswürdiger Proxy ist, gilt als Client. Mehrere Proxys hintereinander müssen deshalb alle eingetragen sein. `X-Real-IP` zählt nur, wenn `X-Forwarded-For` ganz fehlt. Ein Proxy, der `X-Forwarded-For` weder setzt noch entfernt, reicht gefälschte Werte des Clients durch.

Beispiel für nginx:

```nginx
server {
    listen 443 ssl;
    server_name verwaltung.example.org;
    # ssl_certificate und ssl_certificate_key des eigenen Zertifikats

    client_max_body_size 64m;  # Backup-Uploads

    location / {
        proxy_pass https://192.168.1.10:8080;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
    }
}
```

`TRUSTED_PROXY_IPS` enthält dazu die Adresse, unter der der Proxy bei der App ankommt.
