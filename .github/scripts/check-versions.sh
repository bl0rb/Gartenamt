#!/bin/bash
# Prüft, dass alle Versionsangaben im Repository zusammenpassen.
# Aufruf: check-versions.sh [git-tag]   (Tag nur im Release-Workflow)
set -euo pipefail
cd "$(dirname "$0")/../.."

TAG="${1:-}"
VERSION=$(tr -d '[:space:]' < VERSION)
FAILED=0

check() { # Bezeichnung, Istwert, Sollwert
    if [ "$2" = "$3" ]; then
        echo "✅ $1: $2"
    else
        echo "❌ $1: '$2', erwartet '$3'"
        FAILED=1
    fi
}

if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
    echo "❌ VERSION '$VERSION' hat nicht die Form X.Y.Z oder X.Y.Z-rc1"
    FAILED=1
fi

if [ -n "$TAG" ]; then
    check "Git-Tag gegen VERSION" "$TAG" "v$VERSION"
fi

# Vorabversionen (mit Bindestrich) sollen nicht zum Standard für
# Neuinstallationen werden, die Compose-Defaults bleiben dann stehen.
if [[ "$VERSION" != *-* ]]; then
    check "docker-compose.nas.yml (KLEINGARTEN_TAG)" \
        "$(sed -n 's/.*\${KLEINGARTEN_TAG:-\([^}]*\)}.*/\1/p' docker-compose.nas.yml)" "$VERSION"
    check "docker-compose.yml (IMAGE_TAG)" \
        "$(sed -n 's/.*\${IMAGE_TAG:-\([^}]*\)}.*/\1/p' docker-compose.yml)" "$VERSION"
fi

# Die Notizen erscheinen als Text des GitHub-Releases. Vorabversionen verwenden
# die der späteren Version.
NOTES=".github/release-notes/${VERSION%%-*}.md"
if [ -s "$NOTES" ]; then
    echo "✅ Release-Notizen: $NOTES"
else
    echo "❌ Release-Notizen fehlen: $NOTES"
    FAILED=1
fi

# Das Image muss mit derselben Go-Version gebaut werden, mit der die Tests
# laufen. Hebt Dependabot das Builder-Image an, gehört go.mod mit angehoben.
check "Dockerfile (Go-Version gegen go.mod)" \
    "$(sed -n 's/^FROM golang:\([0-9.]*\)-.*/\1/p' Dockerfile)" "$(sed -n 's/^go //p' go.mod)"

exit $FAILED
