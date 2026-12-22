# ASTRONEER

OpenPak's ASTRONEER Server.

| | |
| --- | --- |
| Game | ASTRONEER |
| Network | Nintendo Switch |
| Title ID | `0100E63013E60000` |
| Engine | Unreal Engine 4 (project `Astro`) |
| Licence | AGPL-3.0-only |

## What it serves

| Host | What | Served by |
| --- | --- | --- |
| `g2ee4d000-lp1.s.n.srv.nintendo.net` (NEX / PRUDP) | Matchmaking, NAT traversal, ranking (`23180`/`23181`/`23182`) | [`switch-nex`](https://github.com/openpak/switch-nex) (see [NEX title spec](docs/nex-title-spec.md)) |
| `5ea1.playfabapi.com` | PlayFab UE4 Client API (Nintendo identity via `nx-baas`, EXO Outfitters store, 1:1 QBITS wallet via OpenPak Rewards, MOTD, persisted `UserData`) | this repo (`astroneerd`) |
| local | Health (`/healthz`), readiness (`/readyz`), account data erasure (`DELETE /internal/accounts/{id}/data`) | this repo (`astroneerd`) |

## Run

```sh
GOWORK=off go build -o astroneerd ./cmd/astroneerd
./astroneerd -addr :23560 -health-addr :23561
```

| Flag / env | Meaning |
| --- | --- |
| `-addr` / `ASTRONEER_HTTP_ADDR` | plain HTTP listen address (`:23560`) |
| `-health-addr` / `ASTRONEER_HEALTH_ADDR` | health & internal erasure listen address (`:23561`) |
| `-nex-base` / `ASTRONEER_NEX_BASE` | switch-nex NEX port base for this title (`23180`) |
| `-nex-host` / `ASTRONEER_NEX_HOST` | switch-nex host the console dials |
| `-playfab-url` / `ASTRONEER_PLAYFAB_URL` | optional PlayFab reverse-proxy base URL (empty serves PlayFab locally) |
| `-title-id` / `ASTRONEER_TITLE_ID` | Switch title ID (`0100E63013E60000`) |
| `-nx-internal-url` / `NX_INTERNAL_URL` | `nx-baas` internal API URL (`http://openpak-nx-baas:20070`) for NSA `IdentityToken` verification |
| `-nx-internal-key` / `NX_INTERNAL_KEY` | shared secret for `nx-baas` internal API (also guards account erasure) |
| `-rewards-url` / `REWARDS_EVENTS_URL` | OpenPak Rewards base URL (`http://openpak-rewards:20180`) |
| `-rewards-key` / `REWARDS_EVENTS_KEY` (`_FILE`) | OpenPak Rewards adapter `X-Internal-Key` |
| `-rewards-game` / `ASTRONEER_REWARDS_GAME` | OpenPak Rewards game slug (`astroneer`) |
| `-achievements-addr` / `ASTRONEER_ACHIEVEMENTS_ADDR` | optional OpenPak achievements core gRPC address (`openpak-achievements:20221`) |
| `-achievements-key` / `ASTRONEER_ACHIEVEMENTS_KEY` (`_FILE`) | achievements core internal key (falls back to `ACHIEVEMENTS_INTERNAL_KEY`) |
| `-state-dir` / `ASTRONEER_STATE_DIR` | state directory for persisted PlayFab `UserData` (`/app/state`) |

## Docs

- [Protocol](docs/protocol.md)
- [NEX title spec](docs/nex-title-spec.md)

## Licence

AGPL-3.0-only. See [LICENSE](LICENSE).

## Process termination

Send `SIGTERM` or `SIGINT` and allow at least ten seconds before forcing a stop.
Allow active requests up to six seconds to finish. Long-lived connections can close at the deadline.
Check the service logs before retrying interrupted writes.
