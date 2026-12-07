#!/usr/bin/env bash
# build-apt-repo.sh <debs-dir> <out-dir>
#
# Builds a complete, signed APT repository for the dcide packages, ready to be
# served as static files (GitHub Pages). The repository is STATELESS: it is
# regenerated from scratch on every release and carries only that release's
# packages — older versions stay downloadable from GitHub Releases, and apt
# users always track the latest. That keeps this script free of repo-state
# tooling (no reprepro database to persist between runs).
#
# Layout produced under <out-dir>:
#   pool/main/<pkg>/<pkg>_<ver>_<arch>.deb
#   dists/stable/{InRelease,Release,Release.gpg}
#   dists/stable/main/binary-<arch>/Packages{,.gz}   (one per $architectures)
#   dcide-archive-keyring.gpg       (dearmored public key, for signed-by=)
#   index.html                     (install instructions)
#
# Requirements: dpkg-dev (dpkg-scanpackages), apt-utils (apt-ftparchive), gpg
# with the signing secret key already imported (see APT_SIGNING_KEY in
# release.yml). Fails loudly if no secret key is available — an unsigned apt
# repo is worse than none, because users would have to disable verification.
set -euo pipefail

debs_dir=${1:?usage: build-apt-repo.sh <debs-dir> <out-dir>}
out_dir=${2:?usage: build-apt-repo.sh <debs-dir> <out-dir>}
suite=stable
component=main
# The Linux architectures ONNX Runtime ships for, and so the only ones where
# dcide can answer (see goarch in .goreleaser.yaml). dcide still compiles for
# the rest of Debian's architectures; a package there would install and then
# refuse every question, which is worse than no package.
architectures="amd64 arm64"

if ! gpg --list-secret-keys --with-colons | grep -q '^sec'; then
    echo "build-apt-repo: no GPG secret key imported; refusing to build an unsigned repo" >&2
    exit 1
fi

shopt -s nullglob
debs=("$debs_dir"/*.deb)
if [ ${#debs[@]} -eq 0 ]; then
    echo "build-apt-repo: no .deb files in $debs_dir" >&2
    exit 1
fi

rm -rf "$out_dir"
mkdir -p "$out_dir"

# --- pool/ ------------------------------------------------------------------
# Files are renamed to canonical <pkg>_<ver>_<arch>.deb from their control
# fields: dpkg-scanpackages --arch selects by FILENAME pattern (*_<arch>.deb),
# and GoReleaser's file names do not promise to match Debian's architecture
# names (its armhf deb is "..._linux_armv7.deb", for one).
for deb in "${debs[@]}"; do
    pkg=$(dpkg-deb -f "$deb" Package)
    ver=$(dpkg-deb -f "$deb" Version)
    arch=$(dpkg-deb -f "$deb" Architecture)
    dst="$out_dir/pool/$component/$pkg"
    mkdir -p "$dst"
    cp "$deb" "$dst/${pkg}_${ver}_${arch}.deb"
done

# --- dists/<suite>/<component>/binary-<arch>/Packages -----------------------
# dpkg-scanpackages needs to run from the repo root so the Filename: fields it
# writes are pool/... paths relative to the repo base URL.
cd "$out_dir"
for arch in $architectures; do
    bindir="dists/$suite/$component/binary-$arch"
    mkdir -p "$bindir"
    dpkg-scanpackages --arch "$arch" pool > "$bindir/Packages"
    gzip -9 -k "$bindir/Packages"
done

# Every declared architecture must have found packages. Without this, a build
# that silently produced no arm64 deb still publishes a valid-looking repo with
# an empty arm64 index, and the failure surfaces as "package not found" on a
# user's machine rather than here.
for arch in $architectures; do
    if [ ! -s "dists/$suite/$component/binary-$arch/Packages" ]; then
        echo "build-apt-repo: no packages for $arch; refusing to publish a repo with an empty index" >&2
        exit 1
    fi
done

# --- dists/<suite>/Release + signatures -------------------------------------
apt-ftparchive \
    -o "APT::FTPArchive::Release::Origin=dcide" \
    -o "APT::FTPArchive::Release::Label=dcide" \
    -o "APT::FTPArchive::Release::Suite=$suite" \
    -o "APT::FTPArchive::Release::Codename=$suite" \
    -o "APT::FTPArchive::Release::Components=$component" \
    -o "APT::FTPArchive::Release::Architectures=$architectures" \
    -o "APT::FTPArchive::Release::Description=dcide APT repository (latest release)" \
    release "dists/$suite" > "dists/$suite/Release"
# InRelease (clearsigned, what modern apt fetches) plus a detached Release.gpg
# for older clients.
gpg --batch --yes --clearsign --output "dists/$suite/InRelease" "dists/$suite/Release"
gpg --batch --yes --armor --detach-sign --output "dists/$suite/Release.gpg" "dists/$suite/Release"

# --- public key + landing page ----------------------------------------------
# Dearmored, because sources.list signed-by= wants a binary keyring.
gpg --batch --yes --export --output dcide-archive-keyring.gpg

cat > index.html <<'HTML'
<!doctype html>
<meta charset="utf-8">
<title>dcide APT repository</title>
<style>body{font-family:monospace;max-width:48rem;margin:3rem auto;padding:0 1rem}pre{background:#8882;padding:1rem;overflow-x:auto}</style>
<h1>dcide APT repository</h1>
<p>Signed repository carrying the latest <a href="https://github.com/xen0bit/dcide">dcide</a>
release for Debian/Ubuntu on amd64 and arm64, the architectures ONNX Runtime
runs on. Older versions, and builds for macOS and Windows, live on
<a href="https://github.com/xen0bit/dcide/releases">GitHub Releases</a>.</p>
<pre>
sudo curl -fsSL https://xen0bit.github.io/dcide/dcide-archive-keyring.gpg \
     -o /usr/share/keyrings/dcide-archive-keyring.gpg
echo "deb [signed-by=/usr/share/keyrings/dcide-archive-keyring.gpg] https://xen0bit.github.io/dcide stable main" \
     | sudo tee /etc/apt/sources.list.d/dcide.list
sudo apt update
sudo apt install dcide
</pre>
<p>Then <code>dcide fetch</code> downloads the d1-2B model (about 2 GB) once,
or the first question does:</p>
<pre>
echo "I was charged twice" | dcide "Is this a billing issue?"
</pre>
HTML

echo "build-apt-repo: repository built in $out_dir"
find dists -type f | sort
