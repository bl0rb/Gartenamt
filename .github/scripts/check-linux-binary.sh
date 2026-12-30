#!/bin/bash
# Prüft ein Linux-Programm für amd64 vor der Veröffentlichung: Es läuft auf
# jedem 64-Bit-Prozessor und startet außerhalb des Docker-Images.
# Aufruf: check-linux-binary.sh PROGRAMM
set -euo pipefail

PROGRAM=$(realpath "$1")
WORK=$(mktemp -d)
PID=""
cleanup() {
    [ -z "$PID" ] || kill "$PID" 2>/dev/null || true
    rm -r "$WORK"
}
trap cleanup EXIT

fail() {
    echo "❌ $1"
    exit 1
}

# Je nach Build-System setzt das Programm eine höhere Prozessorstufe voraus
# (x86-64-v3 verlangt AVX2). Der Lader lehnt es auf älteren Rechnern dann ab.
readelf --notes --wide "$PROGRAM" > "$WORK/notes"
ISA=$(sed -n 's/.*x86 ISA needed: //p' "$WORK/notes")
echo "Verlangte Prozessorstufe: ${ISA:-keine Angabe}"
if grep -q 'x86-64-v[2-9]' <<< "$ISA"; then
    fail "Programm läuft nicht auf jedem 64-Bit-Prozessor"
fi

HOME="$WORK" DB_PATH="$WORK/test.db" "$PROGRAM" --no-browser > "$WORK/log" 2>&1 &
PID=$!
for _ in $(seq 60); do
    if curl -fsSk https://localhost:8080/login > /dev/null 2>&1; then
        # Antworten könnte auch ein fremder Dienst auf demselben Port.
        kill -0 "$PID" 2>/dev/null || break
        [ -s "$WORK/test.db" ] || fail "Datenbank wurde nicht angelegt"
        echo "✅ Programm startet, Login-Seite antwortet"
        exit 0
    fi
    kill -0 "$PID" 2>/dev/null || break
    sleep 0.5
done
# Das Protokoll enthält beim ersten Start das Initialpasswort der Wegwerf-Datenbank.
cat "$WORK/log"
fail "Programm startet nicht"
