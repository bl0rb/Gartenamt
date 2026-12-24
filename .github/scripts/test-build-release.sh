#!/bin/bash
# Prüft build-release.sh mit Attrappen für go und docker: Fehler dürfen nicht
# als Erfolg enden, und das Archiv muss beide Image-Tags enthalten.
set -euo pipefail
SCRIPT="$(cd "$(dirname "$0")/../.." && pwd)/build-release.sh"
WORK=$(mktemp -d)
trap 'rm -r "$WORK"' EXIT
mkdir "$WORK/bin"

cat > "$WORK/bin/go" <<'STUB'
#!/bin/bash
case "$1" in
    env) echo test ;;
    build) while [ "$1" != "-o" ]; do shift; done; echo binary > "$2" ;;
esac
STUB
cat > "$WORK/bin/docker" <<'STUB'
#!/bin/bash
echo "$*" >> docker-calls
if [ "$1" = "$FAIL_AT" ]; then
    echo "Daemon-Fehler bei $1" >&2
    exit 1
fi
echo "$*"
STUB
chmod +x "$WORK/bin/go" "$WORK/bin/docker"

run() { # Name, fehlschlagendes docker-Kommando
    mkdir "$WORK/$1"
    cp "$SCRIPT" "$WORK/$1/"
    echo "1.2.3" > "$WORK/$1/VERSION"
    (cd "$WORK/$1" && FAIL_AT="$2" PATH="$WORK/bin:$PATH" bash ./build-release.sh > output 2>&1)
}
fail() {
    echo "❌ $1"
    exit 1
}
ARCHIVE="binary/gartenamt-docker-1.2.3.tar.gz"

run ok nichts || fail "Durchlauf ohne Fehler scheitert"
grep -q "^save gartenamt:1.2.3 gartenamt:latest$" "$WORK/ok/docker-calls" || fail "Archiv enthält nicht beide Tags"
grep -q "gartenamt-docker-1.2.3.tar.gz" "$WORK/ok/binary/CHECKSUMS.txt" || fail "Prüfsumme des Archivs fehlt"

if run build build; then fail "Fehler bei docker build endet als Erfolg"; fi
grep -q "Daemon-Fehler bei build" "$WORK/build/output" || fail "Fehlerursache von docker build wird nicht angezeigt"

if run save save; then fail "Fehler bei docker save endet als Erfolg"; fi
[ ! -e "$WORK/save/$ARCHIVE" ] || fail "Unvollständiges Archiv bleibt liegen"

echo "✅ build-release.sh"
