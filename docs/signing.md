# Permissions and stable signing

## Permissions

The spaceswitch daemon needs Accessibility (System Settings, Privacy & Security, Accessibility), and so does spacekeeper, which also wants Screen Recording ([spacekeeper.md](spacekeeper.md#screen-recording)). Under launchd a binary is its own TCC subject, so grant it to the binary itself, not your terminal. Run from a terminal, a binary is judged by the terminal's grants instead: `spacekeeper inspect` then shows no Accessibility frames, and `spacekeeper place` and `spaceswitch left|right` cannot act, unless the terminal holds Accessibility; run them as launchd one-shot jobs to use the binary's own grant.

## Stable signing

macOS binds an Accessibility or Screen Recording grant to a binary's code signature. An ad-hoc signature (the default) changes its cdhash on every rebuild, so each rebuild orphans the grant, makes macOS re-prompt, and leaves a stale duplicate entry in the Accessibility list. Signing with a stable self-signed identity fixes this for good: the grant then keys on the identifier plus certificate (`identifier "bz.ceh.spaceswitch" and certificate leaf = H"…"`) and survives rebuilds.

The signing identity lives in 1Password, not in any keychain. The build pulls it into a throwaway keychain that is deleted when signing finishes; nothing is written to the login keychain.

One-time setup:

1. `./scripts/gen-signing-cert.sh` generates a self-signed Code Signing certificate (via `openssl`, no Keychain Access) as a password-protected `.p12` and prints the password plus a ready-to-run `op item create`.
2. Run the printed `op item create` to store the `.p12` and its password in 1Password, then `rm` the local `.p12`.
3. `make install` pulls the identity from 1Password into a temporary keychain, signs both binaries, and installs them to `~/bin`. If `op` or the secret is unavailable it stops with an error rather than sign ad-hoc; `ALLOW_ADHOC=1` signs ad-hoc anyway, and the grants then do not survive rebuilds.
4. Remove any existing `spaceswitch`/`spacekeeper` entries from the Accessibility list, then grant once. Future rebuilds keep the grant.

Overrides: `CODESIGN_IDENTITY` (certificate CN, default `spacekit`), `OP_P12_REF` / `OP_P12PW_REF` (the `op://` secret references, default `op://Private/spacekit signing/p12` and `op://Private/spacekit signing/p12password`). Per-machine references can go in a gitignored `signing.local.mk` that the Makefile includes, e.g.:

```make
OP_P12_REF   = op://MyVault/spacekit signing/p12
OP_P12PW_REF = op://MyVault/spacekit signing/p12password
```

Changing a binary's signature (ad-hoc to cert, or a new cert) changes its Designated Requirement, so the existing Accessibility and Screen Recording grants stop matching and you must remove the stale rows and grant once more. Stop the agents first (`launchctl bootout`), then `make install`, re-grant, and bootstrap them again: revoking Accessibility from the running spaceswitch daemon, whose event tap keeps trying to re-enable itself, disrupts mouse focus and clicks until it exits. After that, rebuilds signed with the same cert keep the grants.
