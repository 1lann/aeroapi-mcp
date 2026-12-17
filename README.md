# aeroapi-mcp

A tiny [MCP](https://modelcontextprotocol.io) server that looks up flights in
[FlightAware AeroAPI](https://flightaware.com/commercial/aeroapi/), so Claude
(including claude.ai custom connectors) can find a flight's terminal, gate,
times and status by flight number.

It has one tool, `get_flight`, which calls AeroAPI's `GET /flights/{ident}`
and returns AeroAPI's JSON response unchanged: every field AeroAPI has
(`terminal_origin`, `gate_origin`, `scheduled_out`, `estimated_out`,
`departure_delay`, `aircraft_type`, `codeshares`, ...) is there for the model.

| Argument | |
| --- | --- |
| `ident` | Flight ident (ICAO preferred, e.g. `UAL4`), registration, or `fa_flight_id`. Required. |
| `ident_type` | `designator`, `registration` or `fa_flight_id`. Optional. |
| `start`, `end` | Bounds on scheduled departure, ISO 8601 date or datetime in UTC. At most 10 days back and 2 days ahead. |
| `max_pages` | Pages to fetch, default 1, capped at 5. AeroAPI bills per page. |
| `cursor` | From a previous response's `links.next`. |

AeroAPI only knows flights up to about two days ahead, and terminals and
gates usually appear only a day or two before departure.

## Running

```sh
docker run -p 8080:8080 \
  -e AEROAPI_MCP_TOKEN="$(openssl rand -hex 32)" \
  -e AEROAPI_KEY=your-aeroapi-key \
  ghcr.io/1lann/aeroapi-mcp
```

| Variable | |
| --- | --- |
| `AEROAPI_MCP_TOKEN` | Shared secret, at least 32 characters. |
| `AEROAPI_KEY` | Your AeroAPI key (the Personal tier is enough). |
| `AEROAPI_BASE_URL` | Optional, defaults to `https://aeroapi.flightaware.com/aeroapi`. |

The MCP endpoint is Streamable HTTP (stateless, JSON responses), reachable as
either:

- `https://your-host/mcp/<token>`: for claude.ai custom connectors, which only
  take a URL. Add it under Settings > Connectors > Add custom connector.
- `https://your-host/mcp` with `Authorization: Bearer <token>`: for clients
  that can set headers.

`/healthz` answers `ok`. Every other path is a 404.

Images for `linux/amd64` and `linux/arm64` are built and pushed to
`ghcr.io/1lann/aeroapi-mcp` on every push to `main`; the run summary has the
digest.
