# Message pack release check

Run from the yoke root with PACK_RELEASE set to a disposable fixture directory
outside the system temporary folder. Keep the first pack-capable bashy under
first/ alongside the released outpost. Keep the last released bashy under
released/. Each has its matching prebuilt cache/yoke/mb and cache/yoke/inbox.
Put the two shipped wrapper scripts alone under wrappers/yoke/{mb,inbox}/.
Use platform executable suffixes. Run in a clean environment with no accounts.

    go test -tags packrelease -count=1 -v ./cmd/yoke-pack

The check builds this checkout's pack. Both shared and wire must pass before
signing a message pack. The published empty pack keeps its original release
check. A successful wire probe reads the synthetic hosted account through
outpost shell and reports missing storage for its unconfigured owner circle.
