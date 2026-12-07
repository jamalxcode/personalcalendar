# Signing and notarizing Smart Cal

Smart Cal is ad-hoc signed today. That works, but macOS asks for **Open Anyway** on the first
install, runs downloaded copies from a hidden read-only folder (App Translocation), and can't prove
who made an update. An Apple **Developer ID** fixes all three. The release workflow is ready for it:
once the secrets below exist, the next release is signed with the hardened runtime, notarized by
Apple and stapled — no code changes needed.

## What you need

1. **Join the Apple Developer Program** ($99 a year) at developer.apple.com/programs.
2. **Create a "Developer ID Application" certificate:** Xcode → Settings → Accounts → your team →
   Manage Certificates → + → *Developer ID Application*. Then in Keychain Access, find it under
   *My Certificates*, right-click → Export → save as `cert.p12` with a password.
3. **Make an app-specific password** for notarization at account.apple.com → Sign-In and Security →
   App-Specific Passwords.
4. **Find your Team ID** at developer.apple.com/account → Membership details (10 characters).

## Add these as repository secrets

GitHub → the repository → Settings → Secrets and variables → Actions → New repository secret:

| Secret | Value |
|---|---|
| `MAC_CERT_P12` | the certificate, base64: `base64 -i cert.p12 \| pbcopy` |
| `MAC_CERT_PASSWORD` | the password you exported it with |
| `APPLE_ID` | your Apple ID email |
| `APPLE_TEAM_ID` | the Team ID |
| `APPLE_APP_PASSWORD` | the app-specific password |

The next `VERSION` bump builds a signed, notarized release. Without the secrets, releases stay
ad-hoc signed exactly as before.

## What changes for people using it

- No **Open Anyway**: the app opens like any App Store-less Mac app from a known developer.
- The first signed version asks once more for Calendar and Reminders access (macOS ties permissions
  to the signature); after that, updates keep them.
- The updater's `codesign --verify` keeps working; a swapped or damaged download fails it.

## Building signed locally

```bash
DEVELOPER_ID="Developer ID Application: Your Name (TEAMID)" ./build.sh
```

Add `APPLE_ID`, `APPLE_TEAM_ID` and `APPLE_APP_PASSWORD` with `--ci` to notarize the zip too.
