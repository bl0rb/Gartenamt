# Docker Deployment Guide für NAS

## Schnellstart (empfohlen: fertiges Image von GHCR)

Das NAS baut nichts selbst — es zieht das fertige Image aus der GitHub Container Registry. Alle Daten liegen in `./nas-data/` neben der Compose-Datei.

```bash
# 1. docker-compose.nas.yml in einen Ordner auf dem NAS kopieren,
#    z.B. /volume1/docker/gartenamt

# 2. PFLICHT vor dem ersten Start: Verzeichnisse anlegen und dem
#    Container-Benutzer übertragen (UID/GID 10001, der Container läuft nicht
#    als root). Sonst startet die App nicht oder in einer Endlosschleife neu.
mkdir -p nas-data/gartenamt nas-data/certs
sudo chown -R 10001:10001 nas-data

# 3. Starten
docker compose -f docker-compose.nas.yml up -d

# 4. Logs ansehen (hier steht beim ersten Start das Admin-Passwort!)
docker logs -f gartenamt
```

Danach ist die App unter `https://<nas-ip>:8080` erreichbar (Zertifikatswarnung beim ersten Aufruf ist normal; `TLS_EXTRA_HOSTS=nas.local,192.168.1.10` in einer `.env` neben der Compose-Datei nimmt Hostnamen und IP-Adressen ins Zertifikat auf und vermeidet den Hostname-Mismatch; neue Einträge führen beim nächsten Start zu einem neuen Zertifikat).

**Update auf eine neue Version:**

```bash
# In der .env neben der Compose-Datei, z.B. KLEINGARTEN_TAG=1.3.0
docker compose -f docker-compose.nas.yml pull
docker compose -f docker-compose.nas.yml up -d
```

Datenbank-Migrationen laufen beim Start automatisch. Die Compose-Datei pinnt eine feste Version (`KLEINGARTEN_TAG`) statt eines beweglichen `latest`, damit ein Update reproduzierbar bleibt — ohne neuen Wert in `KLEINGARTEN_TAG` lädt `pull` nur dieselbe Version noch einmal.

### Schlüssel in der .env prüfen (Update auf eine Version nach 1.3.0)

Bis 1.3.0 reichten die Compose-Dateien `APP_SECRET_KEY`, `APP_SECRET_KEY_FILE` und `TRUSTED_PROXY_IPS` nicht in den Container durch. Steht `APP_SECRET_KEY` oder `APP_SECRET_KEY_FILE` bereits in der `.env` neben der Compose-Datei, war der Eintrag bisher wirkungslos: Backups und Mail-Passwörter sind mit dem Schlüssel aus `/data/.app_secret` verschlüsselt. Mit der neuen Compose-Datei würde der Eintrag greifen und vorhandene Backups wären nicht mehr lesbar. Deshalb **vor** dem Update den Eintrag entfernen oder auf den Inhalt von `.app_secret` setzen:

```bash
sudo cat nas-data/gartenamt/.app_secret
```

### Einmalige Umstellung beim Update auf 1.1.0

Ab 1.1.0 läuft der Container nicht mehr als `root`, sondern unter UID/GID `10001`. Das Datenverzeichnis auf dem NAS gehört bisher `root` und muss deshalb einmalig übertragen werden — sonst startet die App mit einem Schreibfehler auf der Datenbank:

```bash
docker compose -f docker-compose.nas.yml down
sudo chown -R 10001:10001 ./nas-data
docker compose -f docker-compose.nas.yml pull
docker compose -f docker-compose.nas.yml up -d
```

Das TLS-Zertifikat liegt jetzt unter `/home/gartenamt/.gartenamt` statt `/root/.gartenamt`; die aktualisierte Compose-Datei mountet den Pfad bereits richtig. Beim ersten Start wird das Zertifikat einmalig neu erzeugt — im Browser erscheint dadurch einmal wieder die bekannte Warnung.

## Offline-Variante (NAS ohne Internetzugang)

Auf einem Rechner mit Docker das Image bauen und als Archiv transferieren:

```bash
# Build mit Version aus der VERSION-Datei (oder ./build-release.sh 0.2.0)
./build-release.sh

# Das erzeugte binary/gartenamt-docker-<version>.tar.gz aufs NAS
# übertragen und dort importieren:
docker load -i gartenamt-docker-<version>.tar.gz
docker run -d --name gartenamt --restart unless-stopped -p 8080:8080 \
  -v gartenamt-data:/data \
  -v gartenamt-certs:/home/gartenamt/.gartenamt \
  gartenamt:<version>
```

Das Archiv enthält das Image unter `gartenamt:<version>` und `gartenamt:latest`.

Hinweis: Beim erneuten Import desselben Versions-Tags zeigen NAS-Tools ggf. einen Konflikt — vor jedem Release die VERSION erhöhen.

## Troubleshooting

### Docker exits with code 1

**Check logs first:**
```bash
docker logs gartenamt
## or with more detail:
docker logs --follow --timestamps gartenamt
```

**Common issues:**

1. **Database permission error**
   - Der Container läuft als UID/GID `10001` und braucht Schreibrechte auf `/data` und auf `/home/gartenamt/.gartenamt` (TLS-Zertifikat)
   - Neuinstallation ohne Schritt 2 oder Update von einer Version vor 1.1.0: `sudo chown -R 10001:10001 ./nas-data`
   
2. **Port already in use**
   - Change port in compose: `8080:8080` → `8000:8080`
   
3. **Missing dependencies**
   - Container needs `libsqlite3-0` (included in the Ubuntu based image)

### Check container status

```bash
# Is the container running?
docker ps

# See all containers (including stopped)
docker ps -a

# Inspect the container
docker inspect gartenamt

# View resource usage
docker stats gartenamt
```

### Rebuild locally on NAS

```bash
# Clone or pull latest
git clone https://github.com/bl0rb/Gartenamt.git
cd Gartenamt

# Build for your NAS architecture
docker build -t gartenamt:latest .

# Required once: the container runs as UID/GID 10001
sudo mkdir -p /mnt/data/gartenamt
sudo chown -R 10001:10001 /mnt/data/gartenamt

# Run in the foreground
docker run -it --name gartenamt \
  -p 8080:8080 \
  -v /mnt/data/gartenamt:/data \
  -v gartenamt-certs:/home/gartenamt/.gartenamt \
  gartenamt:latest
```

### Manual test without compose

```bash
# Build
docker build -t gartenamt:test .

# Run with interactive logging
docker run -it \
  --rm \
  --name gartenamt-test \
  -p 8080:8080 \
  -v kleingarten-test:/data \
  gartenamt:test

# View database (in a second terminal)
docker exec gartenamt-test ls -la /data/
```

## Data Persistence

- Database is stored in `/data/kleingarten.db`
- Mounted as a Docker volume: `gartenamt-data:/data` (`docker-compose.nas.yml`: `./nas-data/gartenamt`)
- TLS certificate: volume `gartenamt-certs:/home/gartenamt/.gartenamt` (`docker-compose.nas.yml`: `./nas-data/certs`)
- Persists even if container is stopped/removed

## Environment Variables

- `DB_PATH` - Database file path (set to `/data/kleingarten.db` in the image)
- `APP_SECRET_KEY`, `APP_SECRET_KEY_FILE`, `TLS_EXTRA_HOSTS`, `TRUSTED_PROXY_IPS` - optional, see [.env.example](.env.example). With Docker Compose put them into a `.env` file next to the compose file.

The image starts the app with `--no-browser` (server mode, HTTPS on all interfaces).

## Performance

For NAS, consider resource limits in docker-compose:
```yaml
deploy:
  resources:
    limits:
      cpus: '1'
      memory: 512M
```

Creating or restoring a backup holds the database in memory once; 512M is enough for the maximum backup upload of 256 MiB (a database of about 192 MiB).
