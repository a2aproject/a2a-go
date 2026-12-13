# API Stability and Deprecation Policy

This policy covers exported packages of `github.com/a2aproject/a2a-go/v2`. Packages under `internal/` carry no compatibility guarantees.

## Source Compatibility

Within a major version (`v2`), API changes are additive: exported identifiers remain in place, function and method signatures remain unchanged, and exported struct fields keep their names and types. Removing or changing them requires a new major version.

### Exported Interfaces

- **Extension-point interfaces** (likely implemented by libraries, e.g. `taskstore.Store`, `a2aclient.Transport`, `a2asrv.AgentExecutor`, `push.ConfigStore`, `workqueue.Queue`, `eventqueue.Manager`): stay stable within a major version. New capabilities are added through optional interfaces checked via type assertion.
- **Application-level interfaces** (unlikely to have third-party library implementations, e.g. `a2asrv.RequestHandler`): in rare cases, such as a new A2A protocol method, a minor release may add a method when custom wrappers are straightforward to update on upgrade.
- **Interfaces with passthrough bases** (`a2asrv.Plugin`, `a2aclient.Plugin`, `a2asrv.CallInterceptor`, `a2aclient.CallInterceptor`): embed the matching `Passthrough*` struct (`PassthroughPlugin`, `PassthroughCallInterceptor`, `PassthroughInterceptor`) so added methods stay source-compatible.
- **Sealed union interfaces** (e.g. `a2a.Event`, `a2a.PartContent`): adding new concrete implementations is additive; type switches should include a `default` branch.

## Behavior Changes and `A2AGODEBUG`

Under [Hyrum's Law](https://www.hyrumslaw.com/), callers can depend on undocumented observable behavior. Bug fixes, security fixes, and spec-alignment changes may alter such behavior in minor or patch releases.

When an observable behavior change is likely to affect existing callers, we provide an opt-out switch via the `A2AGODEBUG` environment variable (`A2AGODEBUG=flag1=1,flag2=1`, modeled after Go's `GODEBUG` and `MCPGODEBUG`). Each switch is maintained for **2 minor releases** (introduced in `v2.N`, removed in `v2.(N+2)`).

## Deprecation

- Deprecated symbols carry a `// Deprecated:` comment naming their replacement (surfaced by `gopls` and `staticcheck`).
- Deprecated APIs keep working for the remainder of the current major version.
- Protocol-level deprecations follow the A2A specification lifecycle.

## Go and Protocol Versions

- **Go version:** minor releases may raise the minimum Go version in `go.mod` to any Go release supported upstream.
- **Protocol version:** `a2a.Version` is the highest A2A protocol version supported by the SDK and may advance across minor releases as support for new minor protocol versions is added.

## Release Notes

`CHANGELOG.md` and GitHub release notes list behavioral changes, deprecations, `A2AGODEBUG` switches (added and removed), and any rare interface-method additions under dedicated headings (such as **Behavior Changes** and **Breaking Changes**).
