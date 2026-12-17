# qedu-cli

Zero-dependency Go CLI and read-only stdio MCP server for Spain's **QEDU** (*Qué Estudiar y Dónde en la Universidad*, Ministerio de Ciencia, Innovación y Universidades — `www.ciencia.gob.es/qedu`): university degrees and masters, cutoff grades (*notas de corte*), places, ECTS credits, tuition price per credit, Social Security labor affiliation rates, and graduate mean contribution bases (*base media de cotización*).

No API key, no account, no cookies, no browser automation, and zero external Go dependencies. Release archives ship `CGO_ENABLED=0` standalone binaries (statically linked on Linux; linked only to standard OS libraries on macOS and Windows) with embedded `time/tzdata`; local `go install` builds work out of the box and report their module version automatically.

## Quick start

```bash
go install github.com/AbrahamCete/qedu-cli/cmd/qedu@latest

# Search undergraduate degrees (Grados) matching "medicina"
qedu search medicina --limit 5 --human

# Filter across Grados and Masters by autonomous community, public universities, and max cutoff grade
qedu search "ingenieria informatica" --nivel ALL --ccaa andalucia --tipo publica --max-nota 11.5 --human

# Inspect full degree details (places, ECTS, EUR/credit, current & previous cutoff grades, field code)
qedu detail --tit 2501362 --centro 41008362 --univ 017 --human

# Fetch graduate Social Security labor insertion indicators for a degree
qedu insertion --tit 2501362 --centro 41008362 --univ 017 --nivel GRADO --ambito 721 --human

# Compare labor insertion indicators by sex for a field of study (ambito 721 = Medicina)
qedu compare --ambito 721 --nivel G --human
```

All commands output structured **JSON** to `stdout` by default; pass `--human` for terminal-safe output sanitized against ANSI escapes, C1/ASCII control characters, and Unicode BiDi/line controls. JSON errors on `stderr` also `\uXXXX`-escape DEL, C1, BiDi, and Unicode line/paragraph controls while preserving decoded JSON values.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `qedu search <query>` | Search Spanish university degrees and masters | `--nivel GRADO\|MASTER\|ALL`, `--ccaa`, `--provincia`, `--universidad`, `--tipo publica\|privada`, `--max-nota <0..14>`, `--sort nota\|titulo\|universidad`, `--limit 20`, `--offset 0`, `--human`, `--timeout` |
| `qedu detail` | Full degree card (places, ECTS, EUR/credit, cutoffs, field code) | `--tit`, `--centro`, `--univ`, `--human`, `--timeout` |
| `qedu insertion` | Graduate Social Security labor insertion & mean contribution base | `--tit`, `--centro`, `--univ`, `--nivel GRADO\|MASTER`, `--ambito`, `--human`, `--timeout` |
| `qedu compare` | Field-of-study labor comparison by sex (Hombre / Mujer / Ambos sexos) | `--ambito`, `--nivel G\|M`, `--human`, `--timeout` |
| `qedu mcp` | Start the read-only stdio MCP server | — |
| `qedu version` | Print CLI version | `--human` |
| `qedu help [command]` | General or per-command usage | — |

Text filters (`--ccaa`, `--provincia`, `--universidad`) use NFC/NFD accent-insensitive matching (`andalucia` matches `Andalucía`, `cataluna` matches `Cataluña`). When `--max-nota` is set, entries without a numeric cutoff grade (`N/A`) are excluded.

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, rate-limit (`403`/`429`), malformed response, or stdout write error |
| `2` | Invalid arguments, flags, numeric bounds, `--timeout <= 0`, or invalid `QEDU_BASE_URL` |
| `3` | Degree, labor insertion, or field comparison data not found |

Errors are emitted on `stderr` as structured JSON by default (or sanitized plain text with `--human`, including early `QEDU_BASE_URL` validation errors).

## MCP server (`qedu mcp`)

`qedu mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdio (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call` (while allowing pre-init `ping`), enforces RFC 8259 JSON whitespace, recursive no-duplicate-key validation across the envelope and `params` (bounded depth 64), typed `_meta.progressToken` (`string | number`), strict UTF-8 and exact integer/finite-float decoding, a 10 MiB per-line input frame cap, active in-flight ID collision rejection, bounded concurrency (4 running / 16 in-flight) with explicit timeout tool errors on server deadlines vs silent suppression on client `notifications/cancelled`, a 5-second EOF drain grace, and prompt shutdown on `SIGTERM` even if stdout is stalled.

```json
{
  "mcpServers": {
    "qedu": {
      "command": "qedu",
      "args": ["mcp"]
    }
  }
}
```

Exposed read-only tools (`readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):

- `qedu_search` — Search Spanish university degrees & masters with client-side filters, sorting, and pagination
- `qedu_detail` — Full degree details (`cod_tit`, `cod_centro`, `cod_univ`)
- `qedu_insertion` — Graduate Social Security labor insertion & mean contribution base
- `qedu_compare_field` — Field-of-study labor comparison by sex (`G` or `M`)

## Data source and honest limits

- **Official portal internal JSON endpoint**: The legacy `qedu.universidades.gob.es` domain no longer resolves in DNS. `qedu-cli` queries the current official QEDU portal's internal keyless HTTP `POST` (`application/x-www-form-urlencoded`) JSON endpoint at `https://www.ciencia.gob.es/home/qedu/main/zona02/0` (`action=tarjeta`, `action=detalle`, `action=detalleIn`, `action=detalleAmb`). Because this is an undocumented portal AJAX endpoint rather than a versioned public API, upstream schema changes are possible without notice.
- **Client-side pagination (`pagination_mode: "client_side"`)**: Upstream QEDU ignores the `offset` form parameter and returns the full match set for a query (up to ~4.7 MiB across the entire ~9,300-entry Spanish catalog). `qedu-cli` applies `--ccaa`, `--provincia`, `--universidad`, `--tipo`, `--max-nota`, `--sort`, `--offset`, and `--limit` deterministically client-side and reports both `upstream_total` and `total_matching`.
- **No fabricated zeros for missing data**: Spanish numeric, currency, and percentage values (`"13,34"`, `"13.34"`, `"12,62 €"`, `"41 826,33 €"`, `"94,92%"`, `"0%"`) are parsed into typed numeric pointers alongside their raw strings (`*_raw`). Missing sentinels (`"N/D"`, `"N/A"`, `"NC"`, `"-"`, `""`) remain `null`/omitted and are never fabricated as `0.0`, while genuine `"0%"` values remain `0`.
- **Terminology honesty (`baseMedia`)**: QEDU does **not** report net or gross average salary (*salario medio*). Its `baseMedia` metric is the **Social Security mean contribution base** (*base media de cotización*, in EUR/year, subject to statutory Social Security contribution caps). Both JSON (`contribution_base_eur` + `terminology_note`) and `--human` output state this explicitly.
- **Not-found behavior**: When a degree has no labor insertion data (common for new degrees or some private universities) or a field code has no comparison rows, QEDU returns JSON `""`, which `qedu-cli` classifies cleanly as `not_found` (exit code `3`). Note that QEDU's server returns HTTP `500` on nonexistent `action=detalle` ID tuples, which `qedu-cli` reports honestly as an upstream error (exit code `1`).
- **Safety guards**: Enforces strict 3-tuple origin matching (`scheme`, `host`, `port`) on redirects without leaking redirect targets; caps decompressed responses at 16 MiB; classifies `403`/`429` at headers without retrying; honors bounded `503 Retry-After` (<=5s); validates all parameters before network I/O.
- **Loopback-only test override**: `QEDU_BASE_URL` accepts only ASCII `localhost` or loopback IPs (`127.0.0.1`, bracketed `[::1]`) without credentials, queries, fragments, or empty ports, solely for local mock testing.

## Development and verification

```bash
gofmt -l .
go vet ./...
go test -race -cover -count=1 ./...

# Opt-in live verification against www.ciencia.gob.es
QEDU_LIVE=1 go test -race -v -count=1 ./internal/qedu
```

## License

MIT — see [LICENSE](LICENSE).
