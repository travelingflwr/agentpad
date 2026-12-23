#!/bin/sh
# Release agentpad: build for macOS and Linux, publish a GitHub release, and
# update the Homebrew formula in travelingflwr/homebrew-tap.
#
# Usage: scripts/release.sh v0.1.0 [notes-file]
set -eu

version=${1:?usage: scripts/release.sh vX.Y.Z [notes-file]}
notes=${2:-}
case $version in v[0-9]*) ;; *) echo "version must look like v0.1.0" >&2; exit 2 ;; esac
plain=${version#v}
repo=travelingflwr/agentpad
tap=travelingflwr/homebrew-tap
root=$(cd "$(dirname "$0")/.." && pwd)
dist="$root/dist/$version"

cd "$root"

# With plume installed, a chart in Rex follows along (release.mmd). Without it,
# or if it has trouble, these do nothing and the release goes on.
if command -v plume >/dev/null 2>&1; then
  eval "$(plume start --no-trap "agentpad $version" scripts/release.mmd || :)"
  step() { plume step "$@" || :; }
else
  step() { :; }
fi
work=
finish() {
  code=$?
  cd "$root"
  [ -z "$work" ] || rm -rf "$work"
  ! command -v plume >/dev/null 2>&1 || plume end "$code" || :
  exit "$code"
}
trap finish EXIT

step clean working
if [ -n "$(git status --porcelain)" ]; then
  echo "commit your changes first" >&2
  exit 1
fi
step clean done
step test working
go vet ./...
go test ./...
step test done
# agentpad-engine, the Agent SDK helper owned agents run on (engine/).
step engine working
(cd engine && bun install --frozen-lockfile && bunx tsc)
step engine done

rm -rf "$dist"
mkdir -p "$dist"
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os=${target%/*}
  arch=${target#*/}
  name="agentpad_${plain}_${os}_${arch}"
  step "${os}_$arch" working
  stage="$dist/$name"
  mkdir -p "$stage"
  GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$stage/agentpad" .
  case $arch in amd64) bunarch=x64 ;; *) bunarch=$arch ;; esac
  (cd engine && bun build --compile --minify --target="bun-$os-$bunarch" src/engine.ts --outfile "$stage/agentpad-engine" >/dev/null)
  cp LICENSE README.md "$stage/"
  tar -C "$dist" -czf "$dist/$name.tar.gz" "$name"
  rm -rf "$stage"
  step "${os}_$arch" done
  echo "built $name.tar.gz"
done
step sums working
(cd "$dist" && shasum -a 256 ./*.tar.gz | sed 's| \./| |' > checksums.txt)
step sums done

step tag working
git tag -a "$version" -m "agentpad $version"
git push origin "$version"
step tag done
step github working
if [ -n "$notes" ]; then
  gh release create "$version" "$dist"/*.tar.gz "$dist/checksums.txt" --repo "$repo" --title "agentpad $version" --notes-file "$notes"
else
  gh release create "$version" "$dist"/*.tar.gz "$dist/checksums.txt" --repo "$repo" --title "agentpad $version" --generate-notes
fi
step github done

# The Homebrew formula.
step brew working
sum() { grep "agentpad_${plain}_$1.tar.gz" "$dist/checksums.txt" | cut -d' ' -f1; }
url="https://github.com/$repo/releases/download/$version"
formula=$(cat <<EOF
class Agentpad < Formula
  desc "Claude Code, at home in Rex: approval sheets and an agent board drawn with kitty graphics"
  homepage "https://github.com/$repo"
  version "$plain"
  license "MIT"

  on_macos do
    on_arm do
      url "$url/agentpad_${plain}_darwin_arm64.tar.gz"
      sha256 "$(sum darwin_arm64)"
    end
    on_intel do
      url "$url/agentpad_${plain}_darwin_amd64.tar.gz"
      sha256 "$(sum darwin_amd64)"
    end
  end

  on_linux do
    on_arm do
      url "$url/agentpad_${plain}_linux_arm64.tar.gz"
      sha256 "$(sum linux_arm64)"
    end
    on_intel do
      url "$url/agentpad_${plain}_linux_amd64.tar.gz"
      sha256 "$(sum linux_amd64)"
    end
  end

  def install
    bin.install "agentpad", "agentpad-engine"
  end

  def caveats
    <<~EOS
      Add the agentpad hooks to Claude Code (backs up settings.json first):
        agentpad install
      Take them out again with: agentpad uninstall
      ★ Like it? A star helps others find it: https://github.com/$repo
    EOS
  end

  test do
    assert_match "agentpad $version", shell_output("#{bin}/agentpad --version")
  end
end
EOF
)
work=$(mktemp -d)
gh repo clone "$tap" "$work/tap" -- --quiet
mkdir -p "$work/tap/Formula"
printf '%s\n' "$formula" > "$work/tap/Formula/agentpad.rb"
cd "$work/tap"
git add Formula/agentpad.rb
git commit -qm "agentpad $version"
git push -q
step brew done
echo "released $version: https://github.com/$repo/releases/tag/$version"
