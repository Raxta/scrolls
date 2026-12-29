# Does Scrolls need a desktop client?

[Русский](desktop.ru.md)

**Keep the browser.** For the first release, [open the board](first-run.md) in a separate browser window. A dedicated icon and a quick way to return to Scrolls do not justify maintaining three more packages. The server still builds with `CGO_ENABLED=0` and has no Wails dependency.

## Who controls the server?

Both Wails options would use a separate Go module. On [a second launch](https://v3.wails.io/guides/single-instance/), the app should focus the existing window.

**Connecting to a running server** keeps MCP sessions open when the window closes. The client connects only to the selected address on `127.0.0.1`. It never starts a server or opens the data directory. Report an error if the port is unavailable or another service responds. The response to `GET /api/v1/health` indicates service health but cannot prove server identity. If the server stops, show the loss of connection and offer to reconnect at the same address.

**A child process** would let users start both programs in one step. The app would need to manage tokens and the child. Abort startup if the port is busy. On close, warn that MCP clients will disconnect. After confirmation, request a clean shutdown of the app’s own child and wait for it to exit. On failure, report the error without an automatic restart.

The `serve` and `reindex` commands lock the local data directory before writing. A second writer fails even on a different port. The server also binds its port before initializing the repository. Older versions without this lock cannot detect a conflict. Stop them before opening the same directory.

## What can we reuse?

A [Wails window](https://v3.wails.io/reference/window/) could load the same URL that serves the Vue app. This keeps the routes, direct links, relative API requests and SSE stream through `EventSource`. Fetch current data after a disconnect because the stream only sends new events. Themes, English and Russian translations and board settings stay in Vue. A separate WebView profile has its own [settings storage](https://developer.mozilla.org/en-US/docs/Web/API/Window/localStorage). Changing the port also separates settings.

The interface reads data without tokens. Anyone who can reach the port has read access. Keep MCP tokens out of the WebView. Expose no Go methods and leave [AllowSimpleEventEmit](https://raw.githubusercontent.com/wailsapp/wails/v3.2.0/v3/pkg/application/webview_window_options.go) off. Restrict window navigation to the selected origin. Open external HTTP and HTTPS links in the browser only on user action. Preserve the server’s security headers for attachment previews and downloads. Check that files never run automatically.

## Distribution costs

A standard [build](https://v3.wails.io/getting-started/installation/) of [Wails 3.2.0](https://v3.wails.io/changelog/) needs Go 1.26 or later. For public distribution, plan for separate [packages](https://v3.wails.io/guides/build/building/) and [signatures](https://v3.wails.io/guides/build/signing/).

| Platform | Build and runtime | Proposed package |
| --- | --- | --- |
| Windows amd64 | WebView2 Runtime. The [NSIS installer](https://v3.wails.io/guides/build/windows/) can download it. | Sign the app and installer with Authenticode. |
| Linux amd64 | Building on Ubuntu 24.04 requires GCC, pkg-config and development headers. The app needs GTK4 and WebKitGTK 6.0 at runtime. | [PGP-signed DEB](https://v3.wails.io/guides/build/linux/). Check libraries separately for other distributions. |
| macOS arm64 | Standard builds target macOS 12 or later. They use Xcode Command Line Tools and [system WebKit](https://v3.wails.io/quick-start/installation/). | Sign the `.app` with a Developer ID Application certificate and submit it to Apple for notarization. |

Update the client manually with a signed package independently of the server. Signature verification is optional in the [built-in Wails updater](https://v3.wails.io/tutorials/04-self-update-a-wails-app/). If Scrolls adds automatic updates, we recommend configuring the updater to verify each package’s signature.

Builds, signing, installation, updates and WebView behavior remain untested on all three platforms. Reconsider a client for a running server when a specific need exceeds browser capabilities.
