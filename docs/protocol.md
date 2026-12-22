# ASTRONEER (Switch) — network protocol

Wire facts read from the Switch executable (`0100E63013E60000`, UE4 project
`Astro`). Sources, in the workspace:

- `internal protocol notes`
- `internal protocol notes`

Keep this file in step with `cmd/astroneerd`. Facts here are protocol-level
only; the recon files stay private and are not copied into this repo.

## Identity

- Title ID: `0100E63013E60000` (findings.json `title_id`).
- Display version: `1.1.42.0` (RECON.md "Source dump").
- Engine: Unreal Engine 4, `OnlineSubsystemSwitch` + `OnlineSubsystemNull`
  (RECON.md "Engine / middleware verdict").

## NEX (statically linked client)

The `main` executable carries a statically linked NEX client (`nn::nex::*`,
~6800 symbols): StationURL, PRUDP endpoint/stream/socket, Kerberos auth,
NAT traversal + relay (RECON.md "Engine / middleware verdict",
findings.json `middleware.nex`).

Client protocols present:

- Authentication, SecureConnection, MatchMaking (+Ext), MatchmakeExtension,
  NATTraversal (+Relay), Ranking2, TicketGranting,
  Notification (+NintendoNotificationEvent), Dns, Http, NATCheck, Health,
  Monitoring (findings.json `nex_protocols`).

Explicitly absent: DataStore, Utility, Messaging, Subscriber
(RECON.md "Engine / middleware verdict", findings.json
`middleware.nex.datastore=false`).

NEX version string was NOT found in the binary; the prior claim of 4.6.5 is
UNCONFIRMED and needs Ghidra follow-up on `nn::nex::VersionInfo::V1..V4`
(RECON.md "Engine / middleware verdict", findings.json
`middleware.nex.version_confirmed=false`).

The NEX server URL, game server ID, and PRUDP key are runtime/config values —
no game-specific host or key literals in the binary (RECON.md
"Engine / middleware verdict"). See [nex-title-spec.md](nex-title-spec.md)
for the registration handoff.

## PlayFab (UE4 plugin)

- TitleId: `5EA1` (`https://5EA1.playfabapi.com/`, CatalogVersion `"astro"`,
  VirtualCurrency `"QB"` for QBITS).
- `DefaultEngine.ini` carries a trailing slash on `ProductionEnvironmentURL`,
  so the Switch client sends double-slash paths (`//Client/...`). `astroneerd`
  collapses repeated slashes before routing and responds `200 OK` to the boot
  connectivity probe `GET /` and `HEAD /`.
- Identity: `LoginWithNintendoServiceAccount` verifies `IdentityToken` against
  `nx-baas` (`POST /internal/switch/identity`), enforces `application_id`
  `0100E63013E60000`, and derives deterministic `PlayFabId` / `EntityId` from
  the verified `baas_user_id`.
- EXO Outfitters & OpenPak Rewards:
  - `GetTitleData` serves `"stores"` mapping `"Switch"` / `"Nintendo"` /
    `"NintendoSwitch"` to `CurrencyStore: "SwitchCurrencyStore"` and
    `ItemStore: "SwitchItemStore"`.
  - `GetTitleNews` returns an `AstroMessageOfTheDayData` JSON payload.
  - `GetCatalogItems` serves the embedded 605-item `v1.47.12.0` catalog (37 base
    + 568 unlockables across suits, palettes, visors, hats, masks, emotes,
    bundles, and photo filters) with exact UE4 `AssetPath`s, bundle
    definitions, featured tags, and live OpenPak Rewards prices (`"QB"`).
  - `GetStoreItems` returns an empty store for `SwitchCurrencyStore` (no paid
    QBITS packs; OpenPak Rewards points are QBITS 1:1) and active Rewards
    offers for `SwitchItemStore`.
  - `GetUserInventory` and `GetPlayerCombinedInfo` query OpenPak Rewards
    `/internal/v1/adapter/inventory`, expanding any owned bundle's
    `BundledItems` so bundles redeemed either in-game or on the website unlock
    all included cosmetics immediately.
  - `PurchaseItem` validates `"QB"`, redeems atomically via OpenPak Rewards
    `/internal/v1/adapter/redeem`, and returns the purchased item(s) (with
    bundle expansion).
  - `GetUserData` / `UpdateUserData` persist per-player customization, outfits,
    emotes, and seen-item state to `ASTRONEER_STATE_DIR/userdata.json` and
    support account erasure via `DELETE /internal/accounts/{id}/data`.
  - Achievements: when `ASTRONEER_ACHIEVEMENTS_ADDR` and `ASTRONEER_ACHIEVEMENTS_KEY`
    (or `ACHIEVEMENTS_INTERNAL_KEY`) are configured, `ExecuteCloudScript`
    `grantAchievementRewards` and achievement player/telemetry events record
    idempotent unlocks in OpenPak's neutral `achievements` core (`network = "switch"`,
    title `0100E63013E60000`).

## What is not here

- No Photon client SDK is linked (0 hits for PhotonPeer/OperationRequest/
  LoadBalancing/ExitGames); only PlayFab-mediated names
  (`PhotonRealtimeAppId`, `PhotonChatAppId`, `PhotonTurnbasedAppId`,
  `GetPhotonAuthenticationToken`). The realtime transport path is TBD —
  likely UE4 replication or NEX (RECON.md "Engine / middleware verdict",
  findings.json `middleware.photon_client_sdk=false`).
- No EOS/Steam online subsystems (RECON.md "Engine / middleware verdict").
- HTTP/TLS stack: `libcurl/7.64.1`, `nghttp2`, UE4 WebSocket driver
  (findings.json `tls_http`).
- Voice: non-Vivox `VoiceChat` (RECON.md "Engine / middleware verdict").

## astroneerd's surface

`astroneerd` is the edge service; the game backends live elsewhere:

- `GET /`, `HEAD /` — `200 OK` (`ok`) for ASTRONEER's boot connectivity probe against `https://5EA1.playfabapi.com/`.
- `GET /healthz` — `ok` (both listeners).
- `GET /readyz` — title, NEX base, and PlayFab mode (local
  TitleId-agnostic, or shim proxy URL).
- `/Client/*`, `/Authentication/*`, `/Event/*`, `/CloudScript/*`, `/Data/*`,
  `/File/*`, `/Profile/*`, `/Economy/*` — PlayFab API served locally (duplicate
  leading slashes like `//Client/*` from the trailing-slash
  `ProductionEnvironmentURL` are normalized before routing so POSTs never
  receive a 307 redirect): logins (`LoginWithNintendoServiceAccount`,
  `LoginWithNintendoSwitchDeviceId`, `LoginWithCustomID`),
  `GetPlayFabIDsFromNintendoSwitchDeviceIds`, `GetPhotonAuthenticationToken`,
  `GetEntityToken`, title/user/account/news/inventory/catalog/store reads,
  `UpdateUserData`, `ExecuteCloudScript`, and event writes; anything else in
  those families succeeds with empty data and is logged as unimplemented.
  `/playfab/*` is an alias for the same API (operation with or without the
  `/Client` segment).
