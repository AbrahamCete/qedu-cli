package qedu

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

const (
	sourceQEDU = "Ministerio de Ciencia, Innovación y Universidades — QEDU (www.ciencia.gob.es/qedu)"

	// ContributionBaseNote clarifies QEDU's Social Security metric terminology honestly.
	ContributionBaseNote = "QEDU reports baseMedia as Social Security mean contribution base (base media de cotización, EUR/year), not net or gross average salary (salario medio)."

	// PaginationNote documents that upstream QEDU ignores offset and returns the full match set.
	PaginationNote = "Upstream QEDU ignores offset and returns the complete match set; filtering, sorting, offset, and limit are applied client-side."
)

// ValidSearchLevels lists canonical level filter values for degree search.
var ValidSearchLevels = []string{"GRADO", "MASTER", "ALL"}

// ValidInsertionLevels lists canonical level values for labor insertion queries.
var ValidInsertionLevels = []string{"GRADO", "MASTER"}

// ValidCompareLevels lists canonical level codes for field-of-study comparison.
var ValidCompareLevels = []string{"G", "M"}

// ValidUniversityTypes lists canonical university ownership filters.
var ValidUniversityTypes = []string{"publica", "privada"}

// ValidSearchSorts lists canonical client-side sort keys.
var ValidSearchSorts = []string{"nota", "titulo", "universidad"}

// DegreeSummary represents one normalized degree or master entry from QEDU search (`action=tarjeta`).
type DegreeSummary struct {
	CodTit             string   `json:"cod_tit"`
	CodCentro          string   `json:"cod_centro"`
	CodUniv            string   `json:"cod_univ"`
	Title              string   `json:"title"`
	Level              string   `json:"level"`
	University         string   `json:"university"`
	UniversityType     string   `json:"university_type,omitempty"`
	UniversityTypeRaw  string   `json:"university_type_raw,omitempty"`
	Center             string   `json:"center,omitempty"`
	CenterType         string   `json:"center_type,omitempty"`
	CCAA               string   `json:"ccaa,omitempty"`
	Province           string   `json:"province,omitempty"`
	ProvinceCode       string   `json:"province_code,omitempty"`
	AcademicYear       string   `json:"academic_year,omitempty"`
	CutoffGrade        *float64 `json:"cutoff_grade,omitempty"`
	CutoffGradeRaw     string   `json:"cutoff_grade_raw,omitempty"`
	Modality           string   `json:"modality,omitempty"`
	ModalityCode       string   `json:"modality_code,omitempty"`
	ForeignLanguage    *bool    `json:"foreign_language,omitempty"`
	ForeignLanguageRaw string   `json:"foreign_language_raw,omitempty"`
}

// SearchResult is the normalized response for `Search`.
type SearchResult struct {
	Query          string          `json:"query"`
	Nivel          string          `json:"nivel"`
	Sort           string          `json:"sort"`
	PaginationMode string          `json:"pagination_mode"`
	UpstreamTotal  int             `json:"upstream_total"`
	TotalMatching  int             `json:"total_matching"`
	Offset         int             `json:"offset"`
	Limit          int             `json:"limit"`
	Count          int             `json:"count"`
	Results        []DegreeSummary `json:"results"`
	Notes          []string        `json:"notes,omitempty"`
	Source         string          `json:"source"`
}

// DegreeDetail represents one normalized degree detail record (`action=detalle`).
type DegreeDetail struct {
	CodTit                 string   `json:"cod_tit"`
	CodCentro              string   `json:"cod_centro"`
	CodUniv                string   `json:"cod_univ"`
	Title                  string   `json:"title"`
	Level                  string   `json:"level,omitempty"`
	FieldCode              string   `json:"field_code,omitempty"`
	University             string   `json:"university,omitempty"`
	UniversityType         string   `json:"university_type,omitempty"`
	UniversityTypeRaw      string   `json:"university_type_raw,omitempty"`
	Center                 string   `json:"center,omitempty"`
	CenterType             string   `json:"center_type,omitempty"`
	CCAA                   string   `json:"ccaa,omitempty"`
	Province               string   `json:"province,omitempty"`
	Modality               string   `json:"modality,omitempty"`
	ForeignLanguage        *bool    `json:"foreign_language,omitempty"`
	ForeignLanguageRaw     string   `json:"foreign_language_raw,omitempty"`
	Places                 *int     `json:"places,omitempty"`
	PlacesRaw              string   `json:"places_raw,omitempty"`
	Credits                *float64 `json:"credits,omitempty"`
	CreditsRaw             string   `json:"credits_raw,omitempty"`
	PricePerCreditEUR      *float64 `json:"price_per_credit_eur,omitempty"`
	PricePerCreditRaw      string   `json:"price_per_credit_raw,omitempty"`
	CutoffGrade            *float64 `json:"cutoff_grade,omitempty"`
	CutoffGradeRaw         string   `json:"cutoff_grade_raw,omitempty"`
	PreviousCutoffGrade    *float64 `json:"previous_cutoff_grade,omitempty"`
	PreviousCutoffGradeRaw string   `json:"previous_cutoff_grade_raw,omitempty"`
	AdmissionGrade         *float64 `json:"admission_grade,omitempty"`
	AdmissionGradeRaw      string   `json:"admission_grade_raw,omitempty"`
	AffiliationRatePct     *float64 `json:"affiliation_rate_pct,omitempty"`
	AffiliationRateRaw     string   `json:"affiliation_rate_raw,omitempty"`
	AcademicYear           string   `json:"academic_year,omitempty"`
	PreviousAcademicYear   string   `json:"previous_academic_year,omitempty"`
	URL                    string   `json:"url,omitempty"`
	Source                 string   `json:"source"`
}

// LaborInsertion represents normalized graduate Social Security insertion indicators (`action=detalleIn`).
type LaborInsertion struct {
	CodTit                         string   `json:"cod_tit"`
	CodCentro                      string   `json:"cod_centro"`
	CodUniv                        string   `json:"cod_univ"`
	Level                          string   `json:"level"`
	FieldCode                      string   `json:"field_code,omitempty"`
	AffiliationRatePct             *float64 `json:"affiliation_rate_pct,omitempty"`
	AffiliationRateRaw             string   `json:"affiliation_rate_raw,omitempty"`
	SelfEmployedPct                *float64 `json:"self_employed_pct,omitempty"`
	SelfEmployedRaw                string   `json:"self_employed_raw,omitempty"`
	PermanentContractPct           *float64 `json:"permanent_contract_pct,omitempty"`
	PermanentContractRaw           string   `json:"permanent_contract_raw,omitempty"`
	UniversityContributionGroupPct *float64 `json:"university_contribution_group_pct,omitempty"`
	UniversityContributionGroupRaw string   `json:"university_contribution_group_raw,omitempty"`
	ContributionBaseEUR            *float64 `json:"contribution_base_eur,omitempty"`
	ContributionBaseRaw            string   `json:"contribution_base_raw,omitempty"`
	TerminologyNote                string   `json:"terminology_note"`
	Source                         string   `json:"source"`
}

// FieldComparisonRow represents one sex breakdown row from `action=detalleAmb`.
type FieldComparisonRow struct {
	Sex                            string   `json:"sex"`
	AffiliationRatePct             *float64 `json:"affiliation_rate_pct,omitempty"`
	AffiliationRateRaw             string   `json:"affiliation_rate_raw,omitempty"`
	SelfEmployedPct                *float64 `json:"self_employed_pct,omitempty"`
	SelfEmployedRaw                string   `json:"self_employed_raw,omitempty"`
	UniversityContributionGroupPct *float64 `json:"university_contribution_group_pct,omitempty"`
	UniversityContributionGroupRaw string   `json:"university_contribution_group_raw,omitempty"`
	ContributionBaseEUR            *float64 `json:"contribution_base_eur,omitempty"`
	ContributionBaseRaw            string   `json:"contribution_base_raw,omitempty"`
}

// FieldComparison represents normalized field-of-study labor comparison by sex (`action=detalleAmb`).
type FieldComparison struct {
	FieldCode       string               `json:"field_code"`
	FieldName       string               `json:"field_name,omitempty"`
	Level           string               `json:"level"`
	LevelLabel      string               `json:"level_label"`
	Rows            []FieldComparisonRow `json:"rows"`
	TerminologyNote string               `json:"terminology_note"`
	Source          string               `json:"source"`
}

// SearchOptions controls QEDU search filtering, sorting, and client-side pagination.
type SearchOptions struct {
	Nivel       string   // GRADO (default), MASTER, or ALL
	CCAA        string   // accent-insensitive substring match
	Provincia   string   // accent-insensitive substring match
	Universidad string   // accent-insensitive substring match
	Tipo        string   // publica or privada
	MaxNota     *float64 // maximum cutoff grade (0..14); excludes entries without numeric cutoff
	Sort        string   // nota (default), titulo, or universidad
	Limit       int      // 0 = all matching (up to 5000); negative invalid
	Offset      int      // 0..100000
}

// ValidationError signals invalid caller arguments (CLI exit 2, MCP -32602).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError signals that QEDU returned no record for the requested IDs or field (CLI exit 3).
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError signals network, HTTP, rate-limit, redirect, or malformed upstream failures (CLI exit 1).
type UpstreamError struct {
	StatusCode int
	Blocked    bool
	RetryAfter string
	Message    string
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Blocked {
		return fmt.Sprintf("upstream rate-limited or blocked request (HTTP %d)", e.StatusCode)
	}
	return fmt.Sprintf("upstream error (HTTP %d)", e.StatusCode)
}

// Raw QEDU JSON payloads verified live against www.ciencia.gob.es/home/qedu/main/zona02/0.
type rawTarjeta struct {
	CodTitula         string `json:"codTitula"`
	CCAA              string `json:"ccaa"`
	Titulacion        string `json:"titulacion"`
	TipoUniversidad   string `json:"tipoUniversidad"`
	NombreCentro      string `json:"nombreCentro"`
	TipoCentro        string `json:"tipoCentro"`
	NombreUniversidad string `json:"nombreUniversidad"`
	NotaCorte         string `json:"notaCorte"`
	Nivel             string `json:"nivel"`
	CodCentro         string `json:"codCentro"`
	CodUniv           string `json:"codUniv"`
	Anio              string `json:"anio"`
	Provincia         string `json:"provincia"`
	CodProvi          string `json:"codProvi"`
	Modalidad         string `json:"modalidad"`
	IdiomaExtranjero  string `json:"idiomaextranjero"`
}

type rawDetalle struct {
	Titulacion        string `json:"titulacion"`
	NombreCentro      string `json:"nombreCentro"`
	TipoCentro        string `json:"tipoCentro"`
	Modalidad         string `json:"modalidad"`
	IdiomaExtranjero  string `json:"idiomaextranjero"`
	Plazas            string `json:"plazas"`
	Tasas             string `json:"tasas"`
	Enlace            string `json:"enlace"`
	TipoUniversidad   string `json:"tipoUniversidad"`
	NombreUniversidad string `json:"nombreUniversidad"`
	CCAA              string `json:"ccaa"`
	Provincia         string `json:"provincia"`
	Creditos          string `json:"creditos"`
	Precio            string `json:"precio"`
	NotaCorte         string `json:"notaCorte"`
	NotaCorteAnt      string `json:"notaCorteAnt"`
	NotaAdmision      string `json:"notaAdmision"`
	Ambito            string `json:"ambito"`
	Nivel             string `json:"nivel"`
	AnioActual        string `json:"anioActual"`
	AnioAnterior      string `json:"anioAnterior"`
}

type rawDetalleIn struct {
	TasaAfiliacion        string `json:"tasaAfiliacion"`
	PorcentajeAutonomos   string `json:"porcentajeAutonomos"`
	PorcentajeIndefinidos string `json:"porcentajeIndefinidos"`
	PorcentajeCotizacion  string `json:"porcentajeCotizacion"`
	BaseMedia             string `json:"baseMedia"`
}

type rawDetalleAmb struct {
	TasaAfiliacion       string `json:"tasaAfiliacion"`
	PorcentajeAutonomos  string `json:"porcentajeAutonomos"`
	PorcentajeCotizacion string `json:"porcentajeCotizacion"`
	BaseMedia            string `json:"baseMedia"`
	Sexo                 string `json:"sexo"`
	Ambito               string `json:"ambito"`
}

// ParseExactJSONInt64 validates strict RFC 8259 JSON number grammar and parses an exact
// int64 without float64 precision loss, underflow-to-zero, or overflow wrap.
// Resource bounds: token length <= 64 bytes and decimal exponent within [-30, +30].
func ParseExactJSONInt64(trimmed []byte) (int64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid integer token")
	}
	if !isStrictJSONNumber(trimmed) {
		return 0, fmt.Errorf("expected valid JSON number")
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		v, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("integer out of range")
		}
		return v, nil
	}
	s := string(trimmed)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp > 30 || exp < -30 {
			return 0, fmt.Errorf("integer exponent out of supported range")
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid numeric token")
	}
	if !rat.IsInt() {
		return 0, fmt.Errorf("number is not an integer")
	}
	num := rat.Num()
	if !num.IsInt64() {
		return 0, fmt.Errorf("integer out of int64 range")
	}
	return num.Int64(), nil
}

// ParseExactJSONFloat64 validates strict RFC 8259 JSON number grammar and parses a finite float64.
func ParseExactJSONFloat64(trimmed []byte) (float64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid number token")
	}
	if !isStrictJSONNumber(trimmed) {
		return 0, fmt.Errorf("expected valid JSON number")
	}
	v, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("number out of finite range")
	}
	return v, nil
}

// isStrictJSONNumber checks RFC 8259 §6 number grammar.
func isStrictJSONNumber(b []byte) bool {
	i := 0
	n := len(b)
	if i < n && b[i] == '-' {
		i++
	}
	if i >= n {
		return false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i == n
}
