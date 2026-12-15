#!/bin/sh
set -eu

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# Include packages outside the executable's import graph. Tests add entry points
# and can also introduce unreachable helpers of their own.
format='{{range .Funcs}}{{.Position}}: {{println .Name}}{{end}}'
deadcode -f="$format" ./... > "$scratch/production"
deadcode -f="$format" -test ./... > "$scratch/tests"

awk '
    FILENAME == ARGV[1] { dead[$0] = 1; print $0, "is unreachable"; next }
    !($0 in dead) { print $0, "is reachable only with tests" }
' "$scratch/tests" "$scratch/production"
test ! -s "$scratch/production" && test ! -s "$scratch/tests"
