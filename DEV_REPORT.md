# NOVA X Panel — DEV build report (upstream 3.11.0 cherry-pick port)

- **Work clone:** `~/workspace/nova-dev-311`
- **Branch:** `dev` only. Base: Nova `main` @ `b13e8b6` ("release: set stable version to 2.10.13")
- **Upstream reference:** MHSanaei/3x-ui tag `v3.11.0` (`c621ba9`), diffed against `v3.10.2` (`608ef4e`)
- **Key discovery:** most Nova files in scope were byte-identical to upstream **v3.10.2**, so the 3.11 changes ported cleanly (file checkout / 3-way patch). Nova's bundled Xray-core pin was **already v26.10.21** (`.github/workflows/release.yml`, `DockerInit.sh`); the "26.10.10" strings in Nova are only comments about xdns shape compatibility. No core pin change was needed.

## Commits on `dev` (in order)

| SHA | Subject |
|---|---|
| `7de2aba` | feat(finalmask): port upstream 3.11 mask editors — source-IP filter, Lua noise script, XDNS-over-DoH options |
| `f4a0fd3` | feat(hosts): port upstream 3.11 per-client hosts, SNI pool, CIDR expansion, host ordering |
| `368aa58` | feat(amneziawg): port upstream 3.11 opt-in kernel datapath (#6877) |
| `c876cee` | build(api): wire kernel-readiness endpoint end-to-end + regenerate frontend API code |
| (this report) | docs: DEV_REPORT |

## What landed

### 1. Finalmask / Xray editor updates (priority 1)
- `filter` source-IP mask editor, Lua noise script field, full XDNS-over-DoH resolver options (DoH TLS / QUIC), `finalmask-presets.ts`, schema + tests — ported from 3.11 (`frontend/src/lib/xray/finalmask*`, related schemas).
- Xray-core: already pinned at **26.10.21** in Nova — verified, no change.

### 2. Per-client hosts (priority 2) — upstream PRs #6620, #6923, #6784, #6895
- `Client/ClientRecord.ClientHostRuleIds` + Clone/Normalize/Encode/Effective host-rule helpers + merge support.
- `Host.Snis`, `Host.SniSharedRandom`, `Host.RandomCount` (SNI pool with shared-random mode).
- New `HostTombstone` table (AutoMigrate + `migrationModels()`); host deletion (single, inbound delete, bulk delete, orphan prune) now writes tombstones via `database.DeleteHosts`.
- Subscription engine: `internal/sub/host_cidr.go` (CIDR host → up to 100 random IPs), `host_order.go` (`subHostSortMode`: inbound-first / hosts-first), `settings_cache.go`; Clash constructor gained a `clashRemoteDNS` argument; new settings keys/getters/validation `subHostSortMode` + `subClashRemoteDNS`; entity `HostGroup` / `AllSetting` fields.
- Client CRUD / link endpoints accept host-rule bindings (hand-ported hunks).
- Frontend: hosts pages (SNI pool editor, random count, drag ordering via `usePointerRowReorder`), host/client schemas.
- Nova's sub `controller.go` merge kept **Nova's OpenVPN subscription routes and the `/sub/` alias**, and added `setNoCacheHeaders`.

### 3. Kernel AmneziaWG opt-in datapath (priority 3) — upstream #6877
- New package `internal/amneziawgkern` (config/manager/ownership/preflight/stats + tests) — opt-in; userspace AmneziaWG path untouched and still the default.
- `ServerSettings.KernelMode` / `Instance.KernelMode`; runtime local dispatch + node capability gating (`wirecodec.CapAmneziaWGKernel = "awg-kernel"`, `NodeCaps`).
- `scripts/install-amneziawg-kernel.sh`; frontend kernel-mode toggle + readiness query.
- New endpoint `GET /panel/api/inbounds/amneziawgKernelReadiness` (RBAC `inbounds/view`) returning `amneziawgkern.HostReadiness()`; registered in `tools/openapigen` allowlist + api-docs endpoints; frontend API code regenerated (`npm run gen`).
- In `inbound.go` only the 3 AWG hunks were hand-applied (normalize signatures, kernel-mode relay-port guard) + WireGuard/AmneziaWG `normalizeWireguardAllowedIPs` case; `port_conflict.go` taken from 3.11.

## Deliberately NOT ported (documented skips)
- **Upstream `KeepAliveValue` ranges** (client keepalive as range strings): Nova keeps scalar `KeepAlive *int`. `internal/sub/keepalive.go` and one spot in `sub/service.go` were adapted to the scalar API. The frontend keepalive zod primitives file was imported so forms compile, but the backend stays scalar — a range string would be rejected at parse time. Porting ranges would touch Nova's client model + Mirza/bot JSON shapes; deferred.
- **ClientFormModal host-picker UI**: host binding works via the API; the upstream modal picker (and its test file) were not ported.
- **TUIC relay-email validation, XDrive inbound validation, fallback-target resync** from 3.11: unrelated to the three priorities; skipped to keep the port reviewable. Note 3.11 `local.go` TUIC resync semantics (`LocalDeps.RequestReconcile`) *were* adopted and `local_tuic_test.go` updated accordingly.
- **`npm ci` lockfile desync** (pre-existing on Nova main: `msw@2.15.0` missing from lock): worked around with `npm install`; the resynced `frontend/package-lock.json` is included in commit `c876cee`.

## Nova-only features — verified present after the port
- RBAC / client ownership: `OwnerAdminId` in `internal/database/model/model.go`, permission wrappers in controllers ✓
- Hashem tunnel: `internal/web/controller/hashem.go` ✓
- OpenVPN manager incl. subscription routes: `internal/web/service/openvpn*.go`, 12 openvpn references in `internal/sub/controller.go` ✓
- Mirza shop bot embedding: references in `internal/web/controller/api.go`, `internal/web/service/server.go` ✓
- MASQUE / TUN protocol schemas ✓

## Build & test results
Toolchain: Go 1.27.3 at `~/workspace/tools/go1.27.3/bin`. **Every go command needs**
`GOTMPDIR=$HOME/workspace/tools/gotmp TMPDIR=$HOME/workspace/tools/gotmp` (the 512 MB `/tmp` tmpfs otherwise kills builds with "no space left on device").

- `go build ./...` — **exit 0** (full repo).
- Targeted suites — **all pass**: `internal/sub`, `internal/database`, `internal/database/dbtest` (harness), `internal/database/model`, `internal/web/service`, `internal/web/entity`, `internal/web/controller`, `internal/web/job`, `internal/web/runtime`, `internal/amneziawg`, `internal/amneziawgkern`, `tools/openapigen`.
- Full `go test ./...`: **49 packages ok, 3 fail — all environmental/pre-existing**:
  - `internal/amneziawgnet` — UDP `sendto: operation not permitted` (sandbox blocks UDP). Reproduced identically on a pristine checkout of Nova main `b13e8b6` → pre-existing, not a regression.
  - `internal/tuic` — same root cause: QUIC/UDP `sendmsg: operation not permitted`, then a 10-minute test timeout in a UDP relay test.
  - `internal/web/service/discord` — `TestGatewayRequestedHeartbeatDoesNotRaceTicker` flake in an untouched package.
- Frontend: `npm run build` (gen:api + vite) — **success** with `NODE_OPTIONS=--max-old-space-size=1536`; real dist emitted to `internal/web/dist/` (the local placeholder `index.html` used during backend-only builds is gitignored and was replaced by the real build).

## Release artifact produced
- `~/workspace/nova-dev-311/build/x-ui` — 82,910,808 bytes, ELF x86-64, built from `c876cee` with
  `-ldflags "-w -s -X github.com/mhsanaei/3x-ui/v3/internal/config.buildCommit=c876cee -X .../internal/config.buildDate=<utc>"`, frontend dist embedded.
  It is **dynamically linked (glibc)** — fine for the Ubuntu 24.04 target server. The official release workflow instead produces a static musl binary via a cross toolchain (not available in this sandbox); reproduce with `.github/workflows/release.yml` if a static binary is required.
- A deploy step still needs, alongside the binary: the Xray-core 26.10.21 binary + geo files in the panel's `bin/` layout (or let the panel's own installer fetch them), and the usual service file — **no server was touched in this task**.

## GitHub push status — BLOCKER
- Local `dev` is complete. `git push origin dev` **could not be executed from this sandbox**: HTTPS push has no stored credentials here, `gh` is not logged in, SSH to github.com is network-blocked, and the GitHub connector's `push_files` is a snapshot API (≤2,000 files / 16 MiB, no history) that cannot carry a 4-commit branch.
- **To finish the push**, from any authenticated environment with this clone:
  `cd ~/workspace/nova-dev-311 && git push origin dev`
- **Verified via `git ls-remote` (2026-11-28): remote `main` = `b13e8b64bc89411bee1e9ecdb88e8933b343f49e` — untouched.** No merge, no force push, nothing was written to `main` locally or remotely. Remote `dev` does not exist yet (pending the push above).
