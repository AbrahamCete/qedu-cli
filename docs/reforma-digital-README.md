# qedu-cli

[qedu-cli](https://github.com/AbrahamCete/qedu-cli), de AbrahamCete (MIT): consulta del portal oficial
**QEDU** (*Qué Estudiar y Dónde en la Universidad*, Ministerio de Ciencia, Innovación y Universidades,
`www.ciencia.gob.es/qedu`) para grados y másteres universitarios en España, con salida JSON y códigos
de salida estables. Incluye búsqueda con filtros por comunidad autónoma, provincia, universidad, tipo
de centro y nota de corte máxima (`search`), ficha completa de titulación con plazas, créditos ECTS,
precio por crédito y notas de corte (`detail`), indicadores de inserción laboral en la Seguridad Social
(`insertion`), comparativa por ámbito de estudio y sexo (`compare`) y servidor MCP (`mcp`). Produce
binarios autónomos de Go (`CGO_ENABLED=0`) sin dependencias externas de Go para Linux, macOS y Windows
(enlazado estático en Linux; bibliotecas estándar del SO en macOS/Windows); para usarlo en local,
sigue su README.

No necesita cuenta ni clave de API y no guarda sesiones, cookies ni ficheros en la máquina. Solo lee
información pública mediante consultas HTTP `POST` de solo lectura al buscador oficial de QEDU: ninguna
orden modifica datos ni realiza trámites. Tampoco instala servicios en segundo plano ni abre
navegadores, bloquea redirecciones que cambien de esquema, host o puerto, y nunca intenta saltarse
CAPTCHAs ni protecciones anti-bot.

`qedu mcp` sirve un servidor MCP por stdio con cuatro herramientas de solo lectura
(`readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, `openWorldHint: true`):
`qedu_search`, `qedu_detail`, `qedu_insertion` y `qedu_compare_field`. Un agente lo arranca en local
con `{"command": "qedu", "args": ["mcp"]}`.

## Límites y fuente de datos

- El antiguo dominio `qedu.universidades.gob.es` ya no resuelve en DNS. La CLI consulta el endpoint
  JSON interno sin autenticación del buscador oficial actual en
  `https://www.ciencia.gob.es/home/qedu/main/zona02/0` (`action=tarjeta`, `detalle`, `detalleIn`,
  `detalleAmb`). Al tratarse de un endpoint AJAX interno del portal y no de una API versionada, el
  contrato de origen puede cambiar sin aviso previo.
- `QEDU_BASE_URL` está restringido a `localhost` ASCII o IPs loopback (`127.0.0.1`, `[::1]`) sin
  credenciales, query, fragmento ni puerto vacío, únicamente para pruebas locales.
- **Paginación en cliente (`pagination_mode: "client_side"`)**: el servidor de QEDU ignora el parámetro
  `offset` y devuelve el conjunto completo de coincidencias de la consulta. La CLI aplica el filtrado
  sin distinción de tildes (NFC/NFD), la ordenación y `--offset`/`--limit` en local, informando siempre
  `upstream_total` y `total_matching`.
- **Sin ceros inventados y terminología precisa**: los importes y porcentajes en formato español
  (`"13,34"`, `"12,62 €"`, `"41 826,33 €"`, `"94,92%"`, `"0%"`) se convierten a campos numéricos
  conservando el texto original (`*_raw`). Los centinelas de ausencia (`"N/D"`, `"N/A"`, `"NC"`, `"-"`,
  vacío) se omiten como `null` sin fabricar `0.0`. El campo `baseMedia` se presenta explícitamente como
  **base media de cotización** a la Seguridad Social (EUR/año), nunca como «salario medio».
- Cuando una titulación o ámbito carece de estadísticas de inserción laboral, QEDU devuelve JSON `""`,
  que la CLI clasifica con código de salida `3` (`not_found`). Ante identificadores inexistentes en
  `action=detalle`, el servidor de QEDU devuelve HTTP `500` (código de salida `1`).
- Aplica límite de respuesta descomprimida de 16 MiB, valida UTF-8 y JSON estricto, reintenta como
  máximo una vez ante errores transitorios `5xx`/red respetando `Retry-After` acotado en `503`, y se
  detiene sin reintentar ante `403` o `429`.
- Los datos proceden del Ministerio de Ciencia, Innovación y Universidades (`www.ciencia.gob.es/qedu`).

## Solapes

No se ha encontrado otro servidor ni CLI de QEDU, titulaciones universitarias o notas de corte en
`packages/` ni en `clis/`.

## Al mover `upstream/`

`upstream/` tiene qedu-cli en el último commit revisado. Lo que instala cada persona lo decide su
README, así que fusionar una PR que mueve `upstream/` no cambia nada para quien la usa. Al revisar un
bump de Dependabot, comprueba que `listTools()` y `handleToolCall()` en `internal/mcp/server.go`,
junto con los métodos y el host en `internal/qedu/client.go`, mantienen únicamente consultas de solo
lectura y que `go.mod` sigue sin dependencias inesperadas.
