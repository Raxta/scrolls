Scrolls offline acceptance

Use only a kit whose SHA-256 you verified with the maintainer.
Extract the entire archive into an empty folder. Keep the directories intact.
The two signed ZIPs are test fixtures. Do not install them manually.

On macOS leave SCROLLS_BROWSER unset to use Safari. The check opens three
local pages in sequence. Each one verifies the ticket automatically and
removes the board when finished. You can close the finished tabs.
If a page does not open, use the current local URL printed in Terminal.
Do not enter passwords or grant Keychain or remote control access.

Windows and Linux use Google Chrome. To use headless Chrome on any system,
set SCROLLS_BROWSER to its absolute executable path. Chrome checks use a
temporary profile.
On Linux and macOS, /usr/bin/script provides the temporary terminal.
No Git, Go, Node.js or GitHub credentials are needed.

From the extracted folder in a terminal, run one command.

macOS arm64 with Safari
    env -u SCROLLS_BROWSER ./check > result.txt

Linux amd64
    ./check > result.txt

Windows amd64 in PowerShell
    .\check.exe > result.txt

Do not change operating system security settings. If launch is blocked,
report that result. Return only result.txt. Success requires a final PASS
and a zero exit code. No result or a partial result blocks acceptance.
