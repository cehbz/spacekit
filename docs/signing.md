# Permissions and stable signing

## Permissions

The spaceswitch daemon needs Accessibility (System Settings, Privacy & Security, Device Control and Data Access on macOS 27; `open "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"` opens it), and so does spacekeeper, which also wants Screen Recording ([spacekeeper.md](spacekeeper.md#screen-recording)). Under launchd a binary is its own TCC subject, so grant it to the binary itself, not your terminal. Run from a terminal, a binary is judged by the terminal's grants instead: `spacekeeper inspect` then shows no Accessibility frames, and `spacekeeper place` and `spaceswitch left|right` cannot act, unless the terminal holds Accessibility; run them as launchd one-shot jobs to use the binary's own grant.

## Stable signing

macOS binds an Accessibility or Screen Recording grant to a binary's code signature. An ad-hoc signature, the linker's default, changes with every build, so each rebuild orphans the grant, makes macOS re-prompt, and leaves a stale duplicate entry in the Accessibility list. Signing with a stable self-signed identity fixes this: the grant then keys on the identifier plus certificate (`identifier "bz.ceh.spaceswitch" and certificate leaf = H"…"`) and survives rebuilds.

The identity's private key lives only in the login keychain, imported so it cannot be exported, and trusts no application. Every signing therefore raises macOS's own dialog, "codesign wants to sign using key "spacekit" in your keychain", which asks for the login keychain password; Deny fails the build. Click Allow, never Always Allow, which would trust `codesign` from then on and sign silently.

`make install` builds each binary with `-buildvcs=false` and signs and installs only those whose bytes changed, so an install asks once for each changed binary and a commit alone changes neither.

One-time setup:

1. `./scripts/gen-signing-cert.sh` makes a self-signed Code Signing certificate with `openssl` and imports it into the login keychain, its key not extractable. No copy is kept: if the key is lost, make a new one and grant once more.
2. `security import` lets `/usr/bin/security` itself use the key without asking. Remove it: open Keychain Access, choose the login keychain, find the private key `spacekit` under Keys, open Get Info (⌘I), and on Access Control select `security` in the list of applications, click −, and Save Changes.
3. `make install` signs both binaries, asking for the password for each, and installs them to `~/bin`.
4. Remove any existing `spaceswitch` and `spacekeeper` entries from the Accessibility list, then grant once. Future rebuilds keep the grant.

`CODESIGN_IDENTITY` names the certificate (default `spacekit`); `make install CODESIGN_IDENTITY=-` signs ad-hoc, and the grants then do not survive rebuilds.

Changing a binary's signature (ad-hoc to cert, or a new cert) changes its Designated Requirement, so the existing Accessibility and Screen Recording grants stop matching and you must remove the stale rows and grant once more. Stop the agents first (`launchctl bootout`), then `make install`, re-grant, and bootstrap them again: revoking Accessibility from the running spaceswitch daemon, whose event tap keeps trying to re-enable itself, disrupts mouse focus and clicks until it exits. After that, rebuilds signed with the same cert keep the grants.
