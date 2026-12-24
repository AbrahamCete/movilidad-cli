# movilidad-cli

Command line tool and read-only MCP server for Spain's open mobility data, published by
the transport ministry (MITMA) at <https://movilidad-opendata.mitma.es> and estimated
from mobile phone records.

It has no dependencies outside the Go standard library, needs no API key, and never
writes to disk.

## Install

```bash
CGO_ENABLED=0 go build -o movilidad ./cmd/movilidad   # Go 1.24 or later
```

Releases provide archives for Linux, macOS, and Windows (`amd64` and `arm64`) with
`checksums.txt`.

## Usage

```bash
# Which days exist? Check this first: coverage is not continuous.
movilidad dates --dataset overnight
movilidad dates --dataset overnight --month 2025-12

# National monthly trips
movilidad monthly --from 2024-01 --to 2024-12 --type interprovincial
movilidad monthly --distance '>50' --human

# Find a MITMA zone by name, MITMA code, or INE code
movilidad zones --query malaga
movilidad zones --query 01013

# Overnight stays in Madrid by people who live in Madrid
movilidad overnight --date 2025-12-08 --zone 28079 --residence 28079

# People in Madrid who made more than two trips
movilidad people --date 2024-12-31 --zone 28079 --trips 2+
```

Output is JSON. Add `--human` for text. Run `movilidad help <command>` for every flag.

| Flag | Meaning |
| --- | --- |
| `--limit`, `--offset` | Page of matching rows (default 100, maximum 1000). `next_offset` gives the next page. Not available in `dates`. |
| `--timeout` | Deadline for the whole command (default `60s`) |
| `--human` | Text output with a `Source:` footer |

| Exit code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, rate limit (`403`/`429`), malformed response, or output error |
| `2` | Invalid arguments or invalid `MOVILIDAD_BASE_URL` |
| `3` | No file is published for that date or month |

## Read the data correctly

Every response has a `warnings` array with the caveats that apply to it:

- **Sparse dates.** Daily overnight files are almost continuous until June 2025. After
  that, only a few days in August, October, and December 2025 exist. `people` files end
  in December 2024. `dates` reads the real file listing.
- **Method change on 1 July 2025.** Volumes before and after are not directly comparable.
- **Partial months.** Monthly totals since July 2025 add up only the few published days.
  December 2025, for example, covers three days.
- **Missing months.** October and November 2023 are absent from the monthly aggregates.
- **Zones are not INE municipalities.** `01009_AM` groups several small municipalities.
  Overnight files give the residence of large cities by district (`2807911`) but the stay
  by municipality (`28079`). `--residence 28079` therefore also matches its districts.
- **Zone names stay as published.** MITMA writes `Prat de Llobregat, El`; `zones --query`
  also finds it as `El Prat de Llobregat`. A few names are corrupted upstream (`CalviÍ` for
  Calvià): both spellings find them, and a warning marks them.
- **Missing values.** `NA`, blank, and unreadable cells are `null`, never `0`. For
  example, some monthly rows contain the text `True` instead of trip-kilometres. A number
  above `1e15` means a corrupt file, and the query fails.

`total_matched` and `personas_sum` cover all matching rows, not only the current page.
Column names and category values keep their original Spanish spelling. In `people`, `2+`
means more than two trips; `2` is a separate group.

### Not included

The daily origin-destination trip files (`viajes`) are roughly 70 to 180 MB each when
compressed. They are left out of the CLI and the MCP server on purpose, so that every
query stays small and fast.

## MCP server

`movilidad mcp` serves newline-delimited JSON-RPC 2.0 over stdio.

```json
{ "mcpServers": { "movilidad": { "command": "movilidad", "args": ["mcp"] } } }
```

| Tool | Command |
| --- | --- |
| `movilidad_list_dates` | `dates` |
| `movilidad_monthly_aggregates` | `monthly` |
| `movilidad_search_zones` | `zones` |
| `movilidad_overnight_stays` | `overnight` |
| `movilidad_daily_people` | `people` |

All tools are read-only and take the same arguments as the commands. Frames are limited to
2 MiB in both directions. Input also has to fit in a 1 MiB queue, so the largest request
that the server accepts is slightly under 1 MiB.

## Network behaviour

- Only `GET` requests to one origin, with an honest `User-Agent`. Redirects must keep the
  same origin, path, and query.
- One retry, only after HTTP `503`, and only if `Retry-After` is absent or at most five
  seconds. Nothing else is retried.
- Daily files are decompressed as a stream, with limits of 16 MiB compressed and 128 MiB
  decompressed. Only the requested page stays in memory.
- Listings, monthly data, and zoning files are cached in memory for 30 minutes, which
  helps long MCP sessions. `source.cached` shows when a response used the cache.
- `dates` lists one year per request, because the firewall in front of the bucket rejects
  some S3 continuation tokens with HTTP `403`.
- `MOVILIDAD_BASE_URL` replaces the origin for tests. It accepts only loopback addresses;
  blank or other values stop the program with exit code `2`.

## Development

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...
MOVILIDAD_LIVE=1 go test -v -count=1 -run TestLive ./...   # queries MITMA
```

## Licences

The code is under the [MIT licence](LICENSE).

The data comes from MITMA, under the
[MITMA open data licence](https://movilidad-opendata.mitma.es/LICENCIA%20de%20datos%20abiertos%20del%20MITMA%2020201203.pdf).
It allows commercial and non-commercial use. You must share raw data under the same
licence, keep the data that you display up to date, and cite the source with a link to
<https://www.mitma.es> or to the page where you downloaded the data:

- **"Datos abiertos MITMA"** for raw data (section 2.2).
- **"Basado en datos abiertos MITMA"** for processed or derived data, such as
  `personas_sum` or your own totals (section 2.2).

Do not suggest that MITMA endorses you, your product, or your use of the data (section
2.4). This project is independent and is not endorsed by MITMA. See also the
[notice in Spanish](docs/reforma-digital-README.md).
