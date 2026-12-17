# qedu-cli

Zero-dependency Go CLI and read-only stdio MCP server for Spain's **QEDU** (*Qué Estudiar y Dónde en la Universidad*, Ministerio de Ciencia, Innovación y Universidades — `www.ciencia.gob.es/qedu`): university degrees and masters, cutoff grades (*notas de corte*), places, ECTS credits, tuition price per credit, Social Security labor affiliation rates 4 years after graduation, and graduate annual mean contribution bases (*base media de cotización*).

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

# Fetch graduate Social Security labor insertion indicators (level and field_code resolved automatically via detail)
qedu insertion --tit 2501362 --centro 41008362 --univ 017 --human

# Compare labor insertion indicators by sex for a field of study (ambito 721 = Medicina)
qedu compare --ambito 721 --nivel G --human
```

Data commands (`search`, `detail`, `insertion`, `compare`) and `version` output structured **JSON** to `stdout` by default; pass `--human` for terminal-safe output sanitized against ANSI escapes, C1/ASCII control characters, and Unicode BiDi/line controls. `help` outputs plain usage text, and `mcp` speaks JSON-RPC 2.0 over stdio. JSON output on both `stdout` and `stderr` also `\uXXXX`-escapes DEL, C1, BiDi, and Unicode line/paragraph controls while preserving decoded JSON values.

## Commands

| Command | Purpose | Key flags |
| --- | --- | --- |
| `qedu search <query>` | Search Spanish university degrees and masters | `--nivel GRADO\|MASTER\|ALL`, `--ccaa`, `--provincia`, `--universidad`, `--tipo publica\|privada`, `--max-nota <0..14>`, `--sort nota\|titulo\|universidad`, `--limit 20`, `--offset 0`, `--human`, `--timeout` |
| `qedu detail` | Full degree card (places, ECTS, EUR/credit, cutoffs, field code) | `--tit`, `--centro`, `--univ`, `--human`, `--timeout` |
| `qedu insertion` | Graduate Social Security labor insertion (4 years after graduation) & annual mean contribution base | `--tit`, `--centro`, `--univ`, `--nivel GRADO\|MASTER` (optional assertion), `--ambito` (optional assertion), `--human`, `--timeout` |
| `qedu compare` | Field-of-study labor comparison (4 years after graduation) by sex (Hombre / Mujer / Ambos sexos) | `--ambito`, `--nivel G\|M`, `--human`, `--timeout` |
| `qedu mcp` | Start the read-only stdio MCP server | — |
| `qedu version` | Print CLI version (`JSON` by default, text with `--human`) | `--human` |
| `qedu help [command]` | General or per-command usage (plain text, including `qedu help help`) | — |

Text filters (`--ccaa`, `--provincia`, `--universidad`) use NFC/NFD accent-insensitive matching (`andalucia` matches `Andalucía`, `cataluna` matches `Cataluña`) with a 200-Unicode-character limit. `--limit` and `--offset` require strict base-10 integers; `--limit 0` returns all matching rows after offset, while positive `--limit` values are capped at `5000`. `--nivel ALL` queries `GRADO + MASTER` (double degrees, double masters, and doctorates are separate QEDU portal levels not queried by this flag). When `--max-nota` is set, exact decimal comparison (`0..14`) excludes entries above the threshold and entries without a numeric cutoff grade (`N/A`).

## Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Upstream, network, rate-limit (`403`/`429`), malformed response, or stdout write / broken pipe (`EPIPE`) error |
| `2` | Invalid arguments, flags, numeric bounds, contradictory insertion metadata, `--timeout <= 0`, or invalid/empty `QEDU_BASE_URL` |
| `3` | Degree, labor insertion, or field comparison data not found |

Errors are emitted on `stderr` as structured JSON by default (or sanitized plain text with `--human`, including early `QEDU_BASE_URL` validation errors). On Unix, `SIGPIPE` is ignored so closed stdout pipes propagate cleanly through exit code `1` instead of terminating via signal 13.

## MCP server (`qedu mcp`)

`qedu mcp` runs a strictly read-only JSON-RPC 2.0 MCP server over stdio (`2025-06-18` and `2024-11-05`). It requires `initialize` before `tools/list` and `tools/call` (while allowing pre-init `ping`), validates known `ClientCapabilities` shapes while preserving extensions, rejects non-empty pagination `cursor` on `tools/list` with `-32602`, enforces RFC 8259 JSON whitespace, single-pass O(N) streaming duplicate-key and nesting-depth (64) validation, typed `_meta.progressToken` (`string | integer`), strict UTF-8 / unpaired UTF-16 surrogate rejection and exact integer/decimal decoding, a 10 MiB JSON payload cap per line (excluding trailing LF/CRLF), canonical integral request ID matching and active in-flight ID collision rejection, bounded concurrency (4 running / 16 in-flight) with explicit timeout tool errors on server/transport deadlines vs silent suppression on client `notifications/cancelled`, one shared bounded 5-second EOF drain and stdout-flush deadline, and prompt shutdown on `SIGTERM` even if stdout is stalled.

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

- `qedu_search` — Search Spanish university degrees & masters (`GRADO`, `MASTER`, or `ALL = GRADO + MASTER`) with client-side filters, sorting, and pagination
- `qedu_detail` — Full degree details (`cod_tit`, `cod_centro`, `cod_univ`)
- `qedu_insertion` — Graduate Social Security labor insertion (4 years after graduation) & annual mean contribution base, verified against `qedu_detail`
- `qedu_compare_field` — Field-of-study labor comparison (4 years after graduation) by sex (`G` or `M`)

## Data source and honest limits

- **Official portal internal JSON endpoint**: The legacy `qedu.universidades.gob.es` domain no longer resolves in DNS. `qedu-cli` queries the current official QEDU portal's internal keyless HTTP `POST` (`application/x-www-form-urlencoded`) JSON endpoint at `https://www.ciencia.gob.es/home/qedu/main/zona02/0` (`action=tarjeta`, `action=detalle`, `action=detalleIn`, `action=detalleAmb`). Because this is an undocumented portal AJAX endpoint rather than a versioned public API, upstream schema changes are possible without notice.
- **Verified insertion attribution & granularity**: Upstream `action=detalleIn` returns metrics without echoing course identity or independently verifying center-level scope. `qedu insertion` / `qedu_insertion` therefore resolves `(cod_tit, cod_centro, cod_univ)` via `action=detalle` first, adopts the authoritative `level` (`GRADO`/`MASTER`) and `field_code` (`ambito`) from `detalle`, rejects explicit `--nivel` or `--ambito` contradictions (exit `2` / MCP `-32602`), propagates `detalle` lookup failures cleanly, and includes `scope_note` documenting that `detalleIn` reports degree-university metrics rather than independently center-scoped figures.
- **Client-side pagination (`pagination_mode: "client_side"`)**: Upstream QEDU ignores the `offset` form parameter and returns the full match set for a query (a snapshot of the `GRADO + MASTER` catalog in 2025–2026 contained ~9,316 entries / ~4.7 MiB). `qedu-cli` stream-decodes rows up to a 25,000-row safety cap (100 rows on `compare`), applies `--ccaa`, `--provincia`, `--universidad`, `--tipo`, `--max-nota`, `--sort`, `--offset`, and `--limit` deterministically client-side, and reports both `upstream_total` and `total_matching`.
- **No fabricated zeros for missing or malformed data**: Spanish numeric, currency, and percentage values (`"13,34"`, `"13.34"`, `"12,62 €"`, `"41 826,33 €"`, `"94,92%"`, `"0%"`) are strictly validated (proper thousands grouping, decimal order, expected unit, and domain bounds) into typed numeric fields alongside their raw strings (`*_raw`). Unavailable numeric fields (`"N/D"`, `"N/A"`, `"NC"`, `"-"`, `""`) are omitted from JSON objects (not emitted as `null` or `0.0`), malformed non-sentinel values are omitted with a warning while preserving `*_raw`, and genuine `"0%"` values remain `0`.
- **Terminology honesty & 4-year horizon (`baseMedia`)**: QEDU labor insertion statistics refer to graduates **4 years after graduation** (*4 años tras egresar*). QEDU does **not** report net or gross average salary (*salario medio*); its `baseMedia` metric is the **annual Social Security mean contribution base** (*base media de cotización*, EUR/year, subject to statutory Social Security contribution caps). Both JSON (`contribution_base_eur` + `terminology_note`) and `--human` output state this explicitly.
- **Not-found vs malformed behavior**: When a degree has no labor insertion data or a field code has no comparison rows, QEDU returns JSON `""` (or `[]` on `compare`), which `qedu-cli` classifies as `not_found` (exit code `3`). Malformed or incompatible HTTP 200 shapes (such as `[null]`, `[{}]`, `{"error":"maintenance"}`, duplicate/case-aliased keys, or level mismatches) are rejected as `upstream_error` (exit code `1`). Note that QEDU's server returns HTTP `500` on nonexistent `action=detalle` ID tuples, which `qedu-cli` reports honestly as an upstream error (exit code `1`).
- **Safety guards**: Enforces strict 3-tuple origin matching (`scheme`, `host`, `port`) on redirects without leaking redirect targets; caps decompressed responses at 16 MiB; rejects duplicate/case-aliased upstream keys and unpaired UTF-16 surrogates; classifies `403`/`429` at headers without retrying; fails closed on multiple/invalid `Retry-After` headers and honors bounded `503 Retry-After` (<=5s); validates all parameters before network I/O.
- **Loopback-only test override**: `QEDU_BASE_URL` accepts only ASCII `localhost` or loopback IPs (`127.0.0.1`, bracketed `[::1]`) without credentials, queries, fragments, or empty ports, solely for local mock testing. An explicitly set empty/whitespace `QEDU_BASE_URL` fails closed (exit `2`, zero network I/O), and loopback-override transports disable proxy selection (`Proxy: nil`) and enforce loopback-only dialing across all redirect hops.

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
