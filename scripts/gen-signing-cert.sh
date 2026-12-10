#!/usr/bin/env bash
# Make the self-signed Code Signing identity that `make install` signs with,
# in the login keychain. The private key is imported non-extractable and no
# copy is kept, so it exists only there. Afterwards, remove /usr/bin/security
# from the key's access list in Keychain Access (docs/signing.md); then every
# use of the key asks for the login keychain password.
set -euo pipefail

CN="${CODESIGN_IDENTITY:-spacekit}"
KC="$HOME/Library/Keychains/login.keychain-db"

if security find-certificate -c "$CN" "$KC" >/dev/null 2>&1; then
  echo "gen-signing-cert.sh: a certificate named $CN is already in the login keychain" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

p12pw=$(openssl rand -hex 16)
openssl req -x509 -newkey rsa:2048 -keyout "$work/key.pem" -out "$work/cert.pem" \
  -days 3650 -nodes -subj "/CN=$CN" \
  -addext "basicConstraints=critical,CA:FALSE" \
  -addext "keyUsage=critical,digitalSignature" \
  -addext "extendedKeyUsage=critical,codeSigning" 2>/dev/null
# -legacy: macOS cannot read the PKCS#12 encryption OpenSSL 3 and later use by default.
legacy=""
openssl pkcs12 -help 2>&1 | grep -q -- '-legacy' && legacy="-legacy"
openssl pkcs12 -export $legacy -inkey "$work/key.pem" -in "$work/cert.pem" \
  -out "$work/id.p12" -name "$CN" -passout "pass:$p12pw"

security import "$work/id.p12" -k "$KC" -P "$p12pw" -x >/dev/null

leaf=$(openssl x509 -in "$work/cert.pem" -outform DER | shasum | awk '{print $1}')
cat <<EOF
Imported $CN into the login keychain (codeSigning, valid 10 years, key not extractable).
Certificate leaf SHA-1: $leaf

Now open Keychain Access, find the private key "$CN" in the login keychain,
and in Get Info > Access Control remove "security" from the applications list
(docs/signing.md).
EOF
