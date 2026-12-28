#!/bin/bash
# Erzeugt THIRD_PARTY_LICENSES: alle fremden Bestandteile der ausgelieferten
# Programme mit Version, Lizenz und vollem Lizenztext.
# Aufruf: third-party-licenses.sh           Datei neu schreiben
#         third-party-licenses.sh --check   nur vergleichen (CI)
#
# Go, Go-Module und SQLite stammen aus Toolchain und Modul-Cache. Die Texte der
# übrigen Bestandteile liegen in static/vendor und packaging/licenses.
set -euo pipefail
cd "$(dirname "$0")/../.."
export LC_ALL=C

FILE="THIRD_PARTY_LICENSES"
MODE="${1:-}"
if [ -n "$MODE" ] && [ "$MODE" != "--check" ]; then
    echo "Aufruf: $0 [--check]"
    exit 2
fi

# Lizenztext und Version müssen zur Toolchain gehören, mit der gebaut wird.
GO_VERSION=$(sed -n 's/^go //p' go.mod)
export GOTOOLCHAIN="go$GO_VERSION"
GOROOT_DIR=$(go env GOROOT)
# Homebrew legt LICENSE eine Ebene über GOROOT ab.
GO_LICENSE="$GOROOT_DIR/LICENSE"
[ -f "$GO_LICENSE" ] || GO_LICENSE="$GOROOT_DIR/../LICENSE"

WORK=$(mktemp -d)
trap 'rm -r "$WORK"' EXIT

fail() {
    echo "❌ $1" >&2
    exit 1
}

# Neue Module bewusst eintragen: Ob ihre Lizenz zur Weitergabe passt, muss ein
# Mensch entscheiden.
license_of() {
    case "$1" in
        fyne.io/systray) echo "Apache-2.0" ;;
        github.com/godbus/dbus/v5) echo "BSD-2-Clause" ;;
        github.com/gorilla/mux) echo "BSD-3-Clause" ;;
        github.com/joho/godotenv) echo "MIT" ;;
        github.com/jung-kurt/gofpdf) echo "MIT, einzelne Dateien ISC" ;;
        github.com/mattn/go-sqlite3) echo "MIT" ;;
        golang.org/x/crypto | golang.org/x/sys) echo "BSD-3-Clause" ;;
        *) fail "Lizenz von $1 prüfen und in $0 eintragen" ;;
    esac
}

section() { # Name, Version, Lizenz, Verwendung, Textdateien...
    local title="$1 $2" license="$3" usage="$4" text
    [ -n "$2" ] || fail "Version von $1 nicht erkannt"
    shift 4
    echo "- $title ($license)" >> "$WORK/overview"
    {
        printf '\n%s\n' "================================================================================"
        printf '%s\nLizenz: %s\nEnthalten in: %s\n' "$title" "$license" "$usage"
        printf '%s\n' "================================================================================"
        for text in "$@"; do
            [ -s "$text" ] || fail "Lizenztext fehlt: $text"
            echo
            cat "$text"
        done
    } >> "$WORK/texts"
}

ALL="allen Programmen und dem Docker-Image"

section "Go (Laufzeit und Standardbibliothek)" "$GO_VERSION" "BSD-3-Clause" "$ALL" \
    "$GO_LICENSE" "$GOROOT_DIR/PATENTS"

# Je Betriebssystem werden andere Module gelinkt (tray_desktop.go).
for target in linux/amd64 windows/amd64 darwin/amd64 darwin/arm64; do
    CGO_ENABLED=1 GOOS="${target%/*}" GOARCH="${target#*/}" go list -deps \
        -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' . > "$WORK/deps"
    sed "/^\$/d; s|\$| ${target%/*}|" "$WORK/deps" >> "$WORK/modules"
done

while read -r path version dir; do
    systems=$(awk -v p="$path" '$1 == p { print $4 }' "$WORK/modules" | sort -u | tr '\n' ' ')
    case "$systems" in
        "darwin linux windows ") usage="$ALL" ;;
        "darwin windows ") usage="den Programmen für Windows und macOS" ;;
        "windows ") usage="dem Programm für Windows" ;;
        "darwin ") usage="dem Programm für macOS" ;;
        *) usage="den Programmen für: $systems" ;;
    esac
    license=$(license_of "$path")
    texts=()
    for text in "$dir"/LICEN[CS]E* "$dir"/COPYING* "$dir"/NOTICE* "$dir"/PATENTS*; do
        [ ! -f "$text" ] || texts+=("$text")
    done
    [ ${#texts[@]} -gt 0 ] || fail "$path $version enthält keinen Lizenztext"
    if [ "$path" = "github.com/jung-kurt/gofpdf" ]; then
        # Diese Dateien nennen im Kopf weitere Rechteinhaber unter ISC-Lizenz.
        for name in def template utf8fontfile; do
            awk '/^\/\*/ { on = 1 } on { print } /\*\// { if (on) exit }' "$dir/$name.go" > "$WORK/gofpdf-$name"
            grep -q "Permission to use" "$WORK/gofpdf-$name" || fail "Lizenzkopf fehlt in $path/$name.go"
            texts+=("$WORK/gofpdf-$name")
        done
    fi
    section "$path" "$version" "$license" "$usage" "${texts[@]}"

    if [ "$path" = "github.com/mattn/go-sqlite3" ]; then
        header="$dir/sqlite3-binding.h"
        awk '/The author disclaims copyright/ { on = 1 } on { print } /never taking more/ { if (on) exit }' \
            "$header" > "$WORK/sqlite"
        section "SQLite" "$(sed -n 's/^#define SQLITE_VERSION  *"\(.*\)"/\1/p' "$header")" \
            "Public Domain" "$ALL (über go-sqlite3)" "$WORK/sqlite"
    fi
done < <(cut -d' ' -f1-3 "$WORK/modules" | sort -u)

section "Bootstrap" "$(sed -n 's/.*Bootstrap v\([0-9.]*\) .*/\1/p' static/vendor/bootstrap.min.css | head -1)" \
    "MIT" "$ALL (Weboberfläche)" static/vendor/bootstrap.LICENSE.txt
# Die Version nennt nur package-lock.json von Bootstrap, nicht das Bundle.
section "Popper" "2.10.2" "MIT" "$ALL (Weboberfläche, Teil des Bootstrap-Bundles)" packaging/licenses/popper.txt
section "Font Awesome Free" \
    "$(sed -n 's/.*Font Awesome Free \([0-9.]*\) by.*/\1/p' static/vendor/fontawesome/css/all.min.css | head -1)" \
    "Schriften SIL OFL 1.1, CSS MIT, Symbole CC BY 4.0" "$ALL (Weboberfläche)" packaging/licenses/fontawesome.txt
section "MinGW-w64" "Laufzeit" "ZPL-2.1 und weitere" "dem Programm für Windows" \
    packaging/licenses/mingw-w64-runtime.txt
section "MinGW-w64" "winpthreads" "MIT, BSD-3-Clause" "dem Programm für Windows" packaging/licenses/winpthreads.txt

{
    echo "Lizenzhinweise zu fremden Bestandteilen von Gartenamt"
    echo
    echo "Gartenamt selbst steht unter der PolyForm Noncommercial License 1.0.0"
    echo "(https://polyformproject.org/licenses/noncommercial/1.0.0). Die Programme und"
    echo "das Docker-Image enthalten außerdem die folgenden Bestandteile unter deren"
    echo "eigenen Lizenzen. Die Lizenzen der Ubuntu-Pakete im Docker-Image liegen dort"
    echo "unter /usr/share/doc."
    echo
    echo "Erzeugt mit .github/scripts/third-party-licenses.sh, nicht von Hand ändern."
    echo
    cat "$WORK/overview" "$WORK/texts"
} > "$WORK/$FILE"

if [ "$MODE" = "--check" ]; then
    if ! diff -u "$FILE" "$WORK/$FILE"; then
        echo "❌ $FILE ist veraltet, bitte .github/scripts/third-party-licenses.sh ausführen"
        exit 1
    fi
    echo "✅ $FILE: $(wc -l < "$WORK/overview" | tr -d ' ') Bestandteile"
else
    cp "$WORK/$FILE" "$FILE"
    echo "✅ $FILE geschrieben"
fi
