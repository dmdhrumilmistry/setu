#!/bin/sh
# Checks what install.sh does when a release's signature is missing or wrong,
# without the network: a stand-in curl serves files from a local directory.
# Needs OpenSSL 3. (CI also installs the real latest release.)
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT INT TERM
mkdir "$t/bin" "$t/release"

cat >"$t/bin/curl" <<'STUB'
#!/bin/sh
out= url=
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift ;;
    https://*) url=$1 ;;
  esac
  shift
done
cp "$RELEASE/${url##*/}" "$out" 2>/dev/null
STUB
chmod +x "$t/bin/curl"

case "$(uname -s)" in Darwin) os=darwin ;; *) os=linux ;; esac
case "$(uname -m)" in arm64 | aarch64) arch=arm64 ;; *) arch=amd64 ;; esac
asset="setu-v9.9.9-$os-$arch"
printf '#!/bin/sh\necho setu v9.9.9\n' >"$t/release/$asset"
if command -v sha256sum >/dev/null; then sum=sha256sum; else sum='shasum -a 256'; fi
(cd "$t/release" && $sum "$asset" >SHA256SUMS)

# try NAME WANT(ok|refused) [VAR=value...]
try() {
  name=$1 want=$2
  shift 2
  rm -rf "$t/dest"
  if env PATH="$t/bin:$PATH" RELEASE="$t/release" SETU_VERSION=v9.9.9 SETU_INSTALL_DIR="$t/dest" "$@" \
    sh "$root/install.sh" >"$t/log" 2>&1; then got=ok; else got=refused; fi
  [ -e "$t/dest/setu" ] && there=ok || there=refused
  if [ "$got" != "$want" ] || [ "$there" != "$want" ]; then
    echo "FAIL $name: want $want, install.sh was $got, binary $there"
    cat "$t/log"
    exit 1
  fi
  echo "ok   $name: $want"
}

try "no signature file" refused
try "no signature file, but allowed" ok SETU_ALLOW_UNSIGNED=1
openssl rand -base64 64 | tr -d '\n' >"$t/release/SHA256SUMS.sig"
try "a signature by another key" refused
try "a signature by another key, unsigned allowed" refused SETU_ALLOW_UNSIGNED=1
