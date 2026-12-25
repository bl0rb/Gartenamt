# Build stage
# Go-Version wie in go.mod (prüft .github/scripts/check-versions.sh). Die
# Basis-Images sind per Digest festgelegt, Dependabot schlägt neue Stände vor.
FROM golang:1.26.12-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS builder

WORKDIR /build

RUN apt-get update && apt-get install -y --no-install-recommends \
    gcc libc6-dev libsqlite3-dev pkg-config && \
    rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download

ARG TARGETARCH=amd64
COPY . .
# Version für die System-Info; ohne Angabe gilt die Datei VERSION.
ARG VERSION=""
RUN CGO_ENABLED=1 go build -a \
    -ldflags "-X github.com/bl0rb/gartenamt/handlers.AppVersion=${VERSION:-$(tr -d '[:space:]' < VERSION)}" \
    -o gartenamt .
RUN ls -lh /build/gartenamt && echo "✅ Binary ready"

# Runtime stage
FROM ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd

RUN apt-get update && apt-get install -y --no-install-recommends \
    libsqlite3-0 ca-certificates curl && \
    rm -rf /var/lib/apt/lists/*

COPY --from=builder /build/gartenamt /usr/bin/gartenamt
RUN chmod +x /usr/bin/gartenamt && \
    ls -lh /usr/bin/gartenamt && \
    echo "✅ Binary installed"

# Lizenzen von Go-Modulen und Weboberfläche. Die der Ubuntu-Pakete liegen
# ebenfalls unter /usr/share/doc.
COPY THIRD_PARTY_LICENSES /usr/share/doc/gartenamt/THIRD_PARTY_LICENSES

# Unprivilegierter Benutzer mit fester UID/GID: /data enthält Datenbank,
# Backups, Exporte und den Backup-Schlüssel .app_secret - das braucht weder
# root noch die bisherigen 0777.
# Ein vom Host eingebundenes Datenverzeichnis muss deshalb dieser UID gehören:
# chown -R 10001:10001 ./nas-data
# Benannte Volumes übernehmen Besitzer und Rechte der hier angelegten Ordner.
RUN groupadd --gid 10001 gartenamt && \
    useradd --uid 10001 --gid 10001 --home-dir /home/gartenamt --create-home gartenamt && \
    mkdir -p /data /home/gartenamt/.gartenamt && \
    chown -R gartenamt:gartenamt /data /home/gartenamt && \
    chmod 750 /data && \
    chmod 700 /home/gartenamt/.gartenamt

# HOME steuert, wo das TLS-Zertifikat abgelegt wird (~/.gartenamt/certs).
ENV HOME=/home/gartenamt

# Fester Datenbankpfad: Ist /data nicht beschreibbar, bricht der Start mit
# einem Fehler ab. Ohne DB_PATH würde die App in ein Verzeichnis außerhalb des
# Volumes ausweichen, dessen Inhalt mit dem Container verloren geht.
ENV DB_PATH=/data/kleingarten.db

USER gartenamt

WORKDIR /data
EXPOSE 8080
VOLUME ["/data"]

CMD ["/usr/bin/gartenamt", "--no-browser"]
