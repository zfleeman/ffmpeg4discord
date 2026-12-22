#!/usr/bin/env bash
# Builds ff4d for every system, plus the Windows installer and the Homebrew and winget files. Everything lands in dist/.
# Usage: packaging/build.sh v1.2.3
set -euo pipefail

version="${1:?Usage: packaging/build.sh v1.2.3}"
if [[ ! "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "The version should look like v1.2.3, not $version" >&2
  exit 1
fi

cd "$(dirname "$0")/.."
mkdir -p dist
rm -rf dist/ff4d-* dist/ff4d.rb dist/install.ps1 dist/checksums.txt dist/winget # only what this script makes

for target in windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
  os="${target%/*}"
  arch="${target#*/}"
  name="ff4d-$os-$arch"
  folder="dist/$name"
  program="ff4d"
  [ "$os" = windows ] && program="ff4d.exe"

  echo "Building $name"
  mkdir "$folder"
  # CGO_ENABLED=0 makes one file that doesn't need any system libraries. -s -w leaves out debugging data.
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$version" \
    -o "$folder/$program" ./cmd/ff4d
  cp LICENSE README.md "$folder"

  if [ "$os" = windows ]; then
    (cd "$folder" && zip -q "../$name.zip" ./*)
  else
    tar -czf "dist/$name.tar.gz" -C "$folder" "$program" LICENSE README.md
  fi
  rm -r "$folder"
done

(cd dist && shasum -a 256 ff4d-* > checksums.txt)

# Fill in the version and checksums, e.g. {{sha256 ff4d-linux-amd64.tar.gz}}
fill_in() {
  local text
  text="$(sed "s/{{version}}/${version#v}/g" "$1")"
  while read -r sum file; do
    text="${text//"{{sha256 $file}}"/$sum}"
  done < dist/checksums.txt
  if [[ "$text" == *"{{"* ]]; then
    echo "$1 still has a blank to fill in" >&2
    exit 1
  fi
  echo "$text" > "$2"
}
fill_in packaging/ff4d.rb dist/ff4d.rb
fill_in packaging/install.ps1 dist/install.ps1
mkdir dist/winget
for file in packaging/winget/*.yaml; do
  fill_in "$file" "dist/winget/$(basename "$file")"
done

echo
cat dist/checksums.txt
