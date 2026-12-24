# gpb Android App

Native Kotlin + Jetpack Compose + Material 3 client for `gpb`'s `/api/v1/` API (`dev.gpb.app`).
It is released with the server and carries the same version number. The easy way to get it is the
`gpb-<version>.apk` on the [latest release](https://github.com/sodre90/gpb/releases/latest).

## Security & Architecture

- **TOFU SHA-256 Certificate Pinning (`TofuTrustManager`, `PinStore`)**: Self-signed LAN HTTPS certificates (e.g. `https://192.168.1.10:8090`) are never blindly trusted. On first connect, you inspect the leaf certificate's SHA-256 fingerprint, SANs, and validity dates before explicitly pinning it. Subsequent connections enforce both SAN/hostname matching and exact leaf SHA-256 equality; certificate changes trigger a MITM/renewal warning.
- **AndroidKeyStore Storage (`SecureStore`)**: The saved server URL, Bearer session token, and pinned certificate fingerprints are encrypted using an AES-256-GCM key held in `AndroidKeyStore`. Vault passphrases and recovery keys are never written to disk.
- **Dual Coil Image Loaders (`MediaLoaders`)**: Library thumbnails use memory + disk cache, while Vault thumbnails strictly disable disk caching (`CachePolicy.DISABLED`) and purge RAM cache immediately on lock, app background, or logout. The covers on the People screen are never written to disk either, and moving a photo to the vault or logging out clears the library's cache, so that no thumbnail of the moved photo, or of a library you have left, stays on the phone.
- **Search and People (`DescriptionSearch`, `PeopleBrowser`)**: Shown only when the server says it can (`recognition` in `/api/v1/status`), so the app works unchanged with a server that has both turned off or is older than 0.7. A description is sent only when it is submitted, never while it is being typed.
- **Vault Privacy Controls**: Applies `WindowManager.LayoutParams.FLAG_SECURE` on unlocked vault and recovery-key screens and auto-locks on background (`Lifecycle.Event.ON_STOP`, toggleable in Settings, enabled by default).
- **Streaming Transfers**: `ProgressRequestBody` streams uploads directly from `ContentResolver` in 64 KiB chunks with live progress; `MediaDownloader` streams downloads directly to `MediaStore` (`Pictures/gpb/<Album>/`, `Movies/gpb/<Album>/`, `Downloads/gpb/`, or `gpb-vault/...`) with cancellation support.
- **Share Sheet Integration (`ShareReceiveActivity`)**: Share photos, videos, or files from any Android app directly into **gpb** to seal into the Vault (even while locked) or upload to a Local Album.

## Build & Test

Requires JDK 21 and the Android SDK (`platforms/android-36`, `build-tools/36.0.0`).

```bash
cd android
./gradlew testDebugUnitTest assembleDebug
```

The debug APK is written to:

```text
app/build/outputs/apk/debug/app-debug.apk
```

`./gradlew assembleRelease` makes the smaller, minified build that releases carry. It is signed only
where `gpbReleaseStoreFile`, `gpbReleaseStorePassword`, `gpbReleaseKeyAlias` and
`gpbReleaseKeyPassword` are set in `~/.gradle/gradle.properties`; anywhere else it comes out as
`app-release-unsigned.apk`. `scripts/release.sh` builds, checks and publishes it.

## Install on a Device

```bash
adb install -r app/build/outputs/apk/debug/app-debug.apk
```

Android will not install a debug build over a released one or the other way round, because the two
are signed with different keys. Uninstall the first one, then sign in again.

## First-Run TOFU Certificate Verification

1. Enter your `gpb` server URL (for example `https://192.168.1.10:8090`) and your web login password.
2. If your server uses a self-signed certificate, **gpb** opens the **Verify server certificate** dialog displaying the formatted SHA-256 fingerprint (`AA:BB:CC:...`), SANs, and validity dates.
3. Confirm the fingerprint matches your server certificate and tap **Trust & pin**.
4. You can inspect or remove pinned certificates anytime under **Settings → Pinned TLS certificates**.
