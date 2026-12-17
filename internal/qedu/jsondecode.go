package qedu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	maxSearchRows        = 25000
	maxCompareRows       = 100
	maxUpstreamJSONDepth = 32
)

var (
	tarjetaModeledFolded = buildFoldedMap(
		"codTitula", "ccaa", "titulacion", "tipoUniversidad",
		"nombreCentro", "tipoCentro", "nombreUniversidad", "notaCorte",
		"nivel", "codCentro", "codUniv", "anio",
		"provincia", "codProvi", "modalidad", "idiomaextranjero",
	)
	detalleModeledFolded = buildFoldedMap(
		"titulacion", "nombreCentro", "tipoCentro", "modalidad",
		"idiomaextranjero", "plazas", "tasas", "enlace",
		"tipoUniversidad", "nombreUniversidad", "ccaa", "provincia",
		"creditos", "precio", "notaCorte", "notaCorteAnt",
		"notaAdmision", "ambito", "nivel", "anioActual", "anioAnterior",
	)
	detalleInModeledFolded = buildFoldedMap(
		"tasaAfiliacion", "porcentajeAutonomos", "porcentajeIndefinidos",
		"porcentajeCotizacion", "baseMedia",
	)
	detalleAmbModeledFolded = buildFoldedMap(
		"tasaAfiliacion", "porcentajeAutonomos", "porcentajeCotizacion",
		"baseMedia", "sexo", "ambito",
	)
)

func buildFoldedMap(keys ...string) map[string]string {
	m := make(map[string]string, len(keys))
	for _, k := range keys {
		m[strings.ToLower(k)] = k
	}
	return m
}

// skipValidatedValue consumes one JSON value from dec, enforcing bounded depth
// and rejecting duplicate keys in nested objects.
func skipValidatedValue(dec *json.Decoder, depth int) error {
	if depth > maxUpstreamJSONDepth {
		return fmt.Errorf("upstream JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kt.(string)
			if !ok {
				return fmt.Errorf("expected string key")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = struct{}{}
			if err := skipValidatedValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := end.(json.Delim); !ok || d != '}' {
			return fmt.Errorf("unterminated JSON object")
		}
		return nil
	case '[':
		for dec.More() {
			if err := skipValidatedValue(dec, depth+1); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := end.(json.Delim); !ok || d != ']' {
			return fmt.Errorf("unterminated JSON array")
		}
		return nil
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}

// decodeStrictStringObject decodes one JSON object from dec, rejecting duplicate keys,
// case-aliased shadows of modeled fields, and non-string values for modeled fields.
// Unrelated extra keys are allowed and validated without being stored.
// Returns the count of modeled keys seen in the object.
func decodeStrictStringObject(dec *json.Decoder, modeledFolded map[string]string, setField func(key, val string)) (int, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return 0, fmt.Errorf("expected JSON object")
	}
	seenExact := make(map[string]struct{}, len(modeledFolded))
	modeledCount := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return 0, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, fmt.Errorf("expected string key")
		}
		if _, dup := seenExact[key]; dup {
			return 0, fmt.Errorf("duplicate JSON key %q", key)
		}
		seenExact[key] = struct{}{}

		if canonical, isModeled := modeledFolded[strings.ToLower(key)]; isModeled {
			if key != canonical {
				return 0, fmt.Errorf("conflicting case-aliased key %q for modeled field %q", key, canonical)
			}
			valTok, err := dec.Token()
			if err != nil {
				return 0, err
			}
			valStr, ok := valTok.(string)
			if !ok {
				return 0, fmt.Errorf("field %q must be a JSON string", key)
			}
			setField(key, valStr)
			modeledCount++
			continue
		}

		if err := skipValidatedValue(dec, 1); err != nil {
			return 0, err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return 0, fmt.Errorf("unterminated JSON object")
	}
	return modeledCount, nil
}

func ensureEOF(dec *json.Decoder) error {
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON tokens")
	}
	return nil
}

func decodeRawTarjeta(dec *json.Decoder) (rawTarjeta, int, error) {
	var r rawTarjeta
	count, err := decodeStrictStringObject(dec, tarjetaModeledFolded, func(k, v string) {
		switch k {
		case "codTitula":
			r.CodTitula = v
		case "ccaa":
			r.CCAA = v
		case "titulacion":
			r.Titulacion = v
		case "tipoUniversidad":
			r.TipoUniversidad = v
		case "nombreCentro":
			r.NombreCentro = v
		case "tipoCentro":
			r.TipoCentro = v
		case "nombreUniversidad":
			r.NombreUniversidad = v
		case "notaCorte":
			r.NotaCorte = v
		case "nivel":
			r.Nivel = v
		case "codCentro":
			r.CodCentro = v
		case "codUniv":
			r.CodUniv = v
		case "anio":
			r.Anio = v
		case "provincia":
			r.Provincia = v
		case "codProvi":
			r.CodProvi = v
		case "modalidad":
			r.Modalidad = v
		case "idiomaextranjero":
			r.IdiomaExtranjero = v
		}
	})
	return r, count, err
}

func decodeRawDetalle(body []byte) (rawDetalle, int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var r rawDetalle
	count, err := decodeStrictStringObject(dec, detalleModeledFolded, func(k, v string) {
		switch k {
		case "titulacion":
			r.Titulacion = v
		case "nombreCentro":
			r.NombreCentro = v
		case "tipoCentro":
			r.TipoCentro = v
		case "modalidad":
			r.Modalidad = v
		case "idiomaextranjero":
			r.IdiomaExtranjero = v
		case "plazas":
			r.Plazas = v
		case "tasas":
			r.Tasas = v
		case "enlace":
			r.Enlace = v
		case "tipoUniversidad":
			r.TipoUniversidad = v
		case "nombreUniversidad":
			r.NombreUniversidad = v
		case "ccaa":
			r.CCAA = v
		case "provincia":
			r.Provincia = v
		case "creditos":
			r.Creditos = v
		case "precio":
			r.Precio = v
		case "notaCorte":
			r.NotaCorte = v
		case "notaCorteAnt":
			r.NotaCorteAnt = v
		case "notaAdmision":
			r.NotaAdmision = v
		case "ambito":
			r.Ambito = v
		case "nivel":
			r.Nivel = v
		case "anioActual":
			r.AnioActual = v
		case "anioAnterior":
			r.AnioAnterior = v
		}
	})
	if err != nil {
		return rawDetalle{}, 0, err
	}
	if err := ensureEOF(dec); err != nil {
		return rawDetalle{}, 0, err
	}
	return r, count, nil
}

func decodeRawDetalleIn(body []byte) (rawDetalleIn, int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var r rawDetalleIn
	count, err := decodeStrictStringObject(dec, detalleInModeledFolded, func(k, v string) {
		switch k {
		case "tasaAfiliacion":
			r.TasaAfiliacion = v
		case "porcentajeAutonomos":
			r.PorcentajeAutonomos = v
		case "porcentajeIndefinidos":
			r.PorcentajeIndefinidos = v
		case "porcentajeCotizacion":
			r.PorcentajeCotizacion = v
		case "baseMedia":
			r.BaseMedia = v
		}
	})
	if err != nil {
		return rawDetalleIn{}, 0, err
	}
	if err := ensureEOF(dec); err != nil {
		return rawDetalleIn{}, 0, err
	}
	return r, count, nil
}

func decodeRawDetalleAmb(dec *json.Decoder) (rawDetalleAmb, int, error) {
	var r rawDetalleAmb
	count, err := decodeStrictStringObject(dec, detalleAmbModeledFolded, func(k, v string) {
		switch k {
		case "tasaAfiliacion":
			r.TasaAfiliacion = v
		case "porcentajeAutonomos":
			r.PorcentajeAutonomos = v
		case "porcentajeCotizacion":
			r.PorcentajeCotizacion = v
		case "baseMedia":
			r.BaseMedia = v
		case "sexo":
			r.Sexo = v
		case "ambito":
			r.Ambito = v
		}
	})
	return r, count, err
}

// streamDecodeSearchArray streams `action=tarjeta` rows, rejecting null/malformed rows,
// duplicate/case-aliased keys, level mismatches, and row counts exceeding maxSearchRows,
// and applies client-side filters incrementally so non-matching rows are not retained.
func streamDecodeSearchArray(body []byte, expectedNivel string, opts SearchOptions) ([]DegreeSummary, int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, 0, &UpstreamError{Message: "QEDU search endpoint returned invalid JSON"}
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, 0, &UpstreamError{Message: "QEDU search endpoint did not return a JSON array"}
	}

	flt := compileSearchFilter(opts)
	var matched []DegreeSummary
	upstreamTotal := 0

	for dec.More() {
		if upstreamTotal >= maxSearchRows {
			return nil, 0, &UpstreamError{Message: fmt.Sprintf("QEDU search response exceeded %d-row safety limit", maxSearchRows)}
		}
		raw, _, err := decodeRawTarjeta(dec)
		if err != nil {
			return nil, 0, &UpstreamError{Message: "QEDU search endpoint returned invalid JSON schema: " + err.Error()}
		}
		summary, err := normalizeTarjetaRow(raw, expectedNivel)
		if err != nil {
			return nil, 0, err
		}
		upstreamTotal++
		if flt.matches(summary) {
			matched = append(matched, summary)
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, 0, &UpstreamError{Message: "QEDU search endpoint returned truncated JSON array"}
	}
	if d, ok := endTok.(json.Delim); !ok || d != ']' {
		return nil, 0, &UpstreamError{Message: "QEDU search endpoint returned invalid JSON array"}
	}
	if err := ensureEOF(dec); err != nil {
		return nil, 0, &UpstreamError{Message: "QEDU search endpoint returned trailing JSON data"}
	}
	return matched, upstreamTotal, nil
}

// streamDecodeCompareArray streams `action=detalleAmb` rows, rejecting null/malformed rows,
// duplicate/case-aliased keys, missing required `sexo`, and row counts exceeding maxCompareRows.
func streamDecodeCompareArray(body []byte, fieldCode, level string) (*FieldComparison, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned invalid JSON"}
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint did not return a JSON array"}
	}

	levelLabel := "GRADO"
	if level == "M" {
		levelLabel = "MASTER"
	}

	var fieldName string
	rows := make([]FieldComparisonRow, 0, 3)
	for dec.More() {
		if len(rows) >= maxCompareRows {
			return nil, &UpstreamError{Message: fmt.Sprintf("QEDU field comparison response exceeded %d-row safety limit", maxCompareRows)}
		}
		raw, modeledCount, err := decodeRawDetalleAmb(dec)
		if err != nil {
			return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned invalid JSON schema: " + err.Error()}
		}
		row, ambName, err := normalizeFieldComparisonRow(raw, modeledCount)
		if err != nil {
			return nil, err
		}
		if fieldName == "" && ambName != "" {
			fieldName = ambName
		}
		rows = append(rows, row)
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned truncated JSON array"}
	}
	if d, ok := endTok.(json.Delim); !ok || d != ']' {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned invalid JSON array"}
	}
	if err := ensureEOF(dec); err != nil {
		return nil, &UpstreamError{Message: "QEDU field comparison endpoint returned trailing JSON data"}
	}

	if len(rows) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("field comparison data not available for ambito=%s nivel=%s", fieldCode, level)}
	}

	return &FieldComparison{
		FieldCode:       fieldCode,
		FieldName:       fieldName,
		Level:           level,
		LevelLabel:      levelLabel,
		Rows:            rows,
		TerminologyNote: ContributionBaseNote,
		Source:          sourceQEDU,
	}, nil
}
