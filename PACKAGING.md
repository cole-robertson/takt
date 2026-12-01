# Packaging

A release is a `v*` tag on `main`; [`.github/workflows/release.yml`](.github/workflows/release.yml) does the rest. [`native-packages.yaml`](native-packages.yaml) is the packaging configuration for [native-packages](https://native-packages.dev), pinned at 0.12.0 there and in both workflows (update all three together).

## Release

1. Write the release notes at `docs/releases/<version>.md` (`v0.2.0`: `docs/releases/0.2.0.md`) and commit them on `main`. The release workflow refuses a tag without them.
2. Tag the commit and push the tag: `git tag v0.2.0 && git push origin v0.2.0`.

The workflow then:

1. checks that the tag is on `main` and has its notes;
2. runs the tests and builds `takt` for Linux, macOS and Windows on amd64 and arm64 (`script/release-build`), each with what its archive holds;
3. signs the Windows programs and builds the Windows Installer packages (Windows signing, below);
4. signs and notarizes the macOS builds (macOS notarization, below);
5. publishes the GitHub release: the archives (`takt_<version>_<os>_<arch>.tar.gz`, `.zip` for Windows, from `script/release-archive`), the MSIs and `checksums.txt`, with the notes as its description;
6. runs [`.github/workflows/packaging.yml`](.github/workflows/packaging.yml) on the run's own archives: native-packages builds the DEB, RPM, Arch and Alpine packages, attaches them, and pushes the AUR (`takt-bin`) and Homebrew (`crmne/homebrew-tap`) recipes from `packaging/arch/` and `packaging/homebrew/` (each only when the repository variable `PUBLISH_AUR` or `PUBLISH_HOMEBREW` is `true`).

## Prereleases

A tag with a `-` (`v0.1.0-rc.1`, `-alpha.N`, `-beta.N`) runs the same workflow as a prerelease: everything is built, signed and notarized, and the GitHub release is marked a prerelease. Its notes are `docs/releases/0.1.0-rc.1.md` if committed, else those of the release it previews (`0.1.0.md`). Its Linux packages are DEB and RPM alone, from [`native-packages.preview.yaml`](native-packages.preview.yaml), attached to the prerelease; native-packages builds a prerelease no Arch or Alpine package or recipe and publishes it nowhere but GitHub, so the AUR, the Homebrew tap and takt.now never see one. Both configurations share the packages' metadata in [`packaging/nfpm.yaml`](packaging/nfpm.yaml). Delete a test prerelease with `gh release delete v0.1.0-rc.1 --cleanup-tag`.

`takt.now/install` installs the newest release's archive for the machine it runs on.

To try the packages without publishing anything, run the Packaging workflow by hand with no version: it builds snapshot Linux packages and recipes and keeps them as a workflow artifact.

## Windows signing

Tag releases sign `takt.exe`, `takt-worker.exe` (the windowed build the worker's Scheduled Task runs) and the MSIs with Azure Artifact Signing, as **PlentyLabs UG (haftungsbeschränkt) & Co. KG**, through native-packages: `windows.signing` in `native-packages.yaml` turns it on, `native-packages sign-windows` signs both programs before the zip and the MSI pack them, and `native-packages build` signs each MSI before recording its checksum. Each signature is SHA-256 Authenticode with Microsoft's RFC 3161 timestamp, checked before the job uploads anything. The account is the one Carmine's Windows apps share, managed in `crmne/terraform` (`azure/signing.tf`).

Azure Artifact Signing doesn't run on Arm runners, so the `windows` job runs on x64 and signs and packages both architectures.

No secret is involved. The `windows` job runs in this repository's `windows-signing` environment, which deploys only from `v*` tags, and signs in through GitHub's OIDC token as an Entra app that trusts only that environment and holds the "Artifact Signing Certificate Profile Signer" role on the account. The environment's variables, none of them secret, are `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID`, `AZURE_SIGNING_ENDPOINT`, `AZURE_SIGNING_ACCOUNT` and `AZURE_SIGNING_PROFILE`.

Without the signing variables, releases build unsigned; with only some of them, the Windows job fails rather than ship unsigned.

A worker joined with an unsigned build makes `takt-worker.exe` itself, from `takt.exe`; a signed one a release installed stays as it is, since patching `takt.exe` would leave it unsigned.

## Windows Installer package

[`packaging/windows/takt.wxs`](packaging/windows/takt.wxs) (WiX 5) installs `takt.exe` and `takt-worker.exe` for the current user, without administrator rights, in `%LOCALAPPDATA%\takt\bin`, where the install line puts them too, and adds that folder to the user's `PATH`. An update replaces them; uninstalling removes them and the `PATH` entry, never Takt's state or cache. [`packaging/windows/msi.ps1`](packaging/windows/msi.ps1) builds it for native-packages' `msi` targets.

## macOS notarization

`takt` is a command-line program, not an app, so it ships in its archive rather than a DMG: the `macos` job hands each Mac build's directory to `native-packages notarize-macos`, which signs a copy with the Developer ID and submits it to Apple through a ZIP, then archives the signed directory. A bare executable can't carry a stapled ticket; Gatekeeper looks the ticket up online. Configure these repository secrets:

- `APPLE_CERTIFICATE_P12`: base64 PKCS#12 Developer ID Application certificate and private key.
- `APPLE_CERTIFICATE_PASSWORD`: its export password.
- `APPLE_SIGNING_IDENTITY`: the exact `Developer ID Application: Name (TEAMID)` identity.
- `APPLE_ID`, `APPLE_TEAM_ID`, `APPLE_APP_PASSWORD`: the Apple account's email, Team ID and an app-specific password.

A complete set signs and notarizes; none ships the builds unsigned; an incomplete set fails.

## One-time setup

- The GitHub repository `crmne/takt`, with a `windows-signing` environment limited to `v*` tags and the six variables above.
- An Entra app trusting `crmne/takt`'s `windows-signing` environment, with the Signer role on the signing account: add it to `crmne/terraform` (`azure/signing.tf`) as Spotifast's is.
- The Apple secrets above on the repository.
- For the recipes: `AUR_SSH_KEY`, `AUR_KNOWN_HOSTS` and `HOMEBREW_TAP_SSH_KEY` secrets (`packaging.yml`).
