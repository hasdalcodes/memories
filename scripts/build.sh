#!/bin/sh
# Builds the memories server and every plugin in plugins/*/ with the same
# Go toolchain, flags and go.mod, so the plugins can be loaded (Go refuses
# plugins built from different package versions).
#
#   scripts/build.sh            -> bin/memories, bin/plugins/<name>.so
#   OUT=/opt/memories scripts/build.sh
#
# Extra go build flags can be given in GOFLAGS (they apply to both).
set -eu
cd "$(dirname "$0")/.."
out=${OUT:-bin}
mkdir -p "$out/plugins"

echo "go: $(go version)"
go build -o "$out/memories" ./cmd/memories
echo "built $out/memories"

for dir in plugins/*/; do
	[ -f "${dir}main.go" ] || continue
	name=$(basename "$dir")
	go build -buildmode=plugin -o "$out/plugins/$name.so" "./$dir"
	echo "built $out/plugins/$name.so"
done
