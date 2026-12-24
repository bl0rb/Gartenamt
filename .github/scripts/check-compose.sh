#!/bin/bash
# Prüft alle Compose-Dateien ohne Docker-Daemon: Die dokumentierten Variablen
# kommen im Container an, nicht gesetzte bleiben ungesetzt, und Daten sowie
# TLS-Zertifikat liegen auf einem Volume.
set -euo pipefail
cd "$(dirname "$0")/../.."

VARIABLES="APP_SECRET_KEY APP_SECRET_KEY_FILE TLS_EXTRA_HOSTS TRUSTED_PROXY_IPS"
FAILED=0
EMPTY_ENV=$(mktemp)
FULL_ENV=$(mktemp)
trap 'rm -f "$EMPTY_ENV" "$FULL_ENV"' EXIT
for name in $VARIABLES; do
    unset "$name"
    echo "$name=wert-$name" >> "$FULL_ENV"
done

fail() {
    echo "❌ $1"
    FAILED=1
}

for file in docker-compose.yml docker-compose.nas.yml docker-compose.modular.yml; do
    # Wie eine .env-Datei neben der Compose-Datei
    with=$(docker compose --env-file "$FULL_ENV" -f "$file" config)
    without=$(docker compose --env-file "$EMPTY_ENV" -f "$file" config)
    for name in $VARIABLES; do
        grep -q "^ *$name: wert-$name\$" <<< "$with" || fail "$file: $name kommt nicht im Container an"
        # Eine leere Variable würde den Wert aus /data/.env verdecken.
        if grep -Eq "^ *$name: *(\"\"|'')\$" <<< "$without"; then
            fail "$file: $name wird leer statt ungesetzt übergeben"
        fi
    done
    for target in /data /home/gartenamt/.gartenamt; do
        grep -q "^ *target: $target\$" <<< "$with" || fail "$file: kein Volume für $target"
    done
    echo "geprüft: $file"
done

exit $FAILED
