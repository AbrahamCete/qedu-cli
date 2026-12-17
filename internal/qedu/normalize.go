package qedu

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxQueryLength = 200
	maxCodeLength  = 32
	maxLimitValue  = 5000
	maxOffsetValue = 100000
	maxCutoffGrade = 14.0
)

type expectedUnit int

const (
	unitNone expectedUnit = iota
	unitPercent
	unitEuro
	unitAnySingle
)

// isMissingSentinel reports whether a raw QEDU field represents missing/unavailable data.
func isMissingSentinel(raw string) bool {
	t := strings.TrimSpace(raw)
	if t == "" || t == "-" || t == "--" {
		return true
	}
	switch strings.ToUpper(t) {
	case "N/D", "N/A", "NC", "NULL", "S/D", "SIN DATOS":
		return true
	default:
		return false
	}
}

func isGroupingSpace(r rune) bool {
	return r == ' ' || r == '\u00a0' || r == '\u202f'
}

func trimSpanishOuterSpace(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u202f'
	})
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseSpanishIntPart validates an unsigned integer part with optional strict thousands grouping:
// - plain ASCII digits ("41826", "0", "352")
// - space-grouped thousands ("41 826", "41\u00a0826", "1 234 567"): first group 1-3 digits, all following groups exactly 3 digits
// - dot-grouped thousands ("41.826", "1.234.567") when allowDotThousands is true: same 1-3 then 3-digit grouping
// Mixed dot+space grouping and invalid group sizes ("1 2", "1.2.3", "1234.567") are rejected.
func parseSpanishIntPart(s string, allowDotThousands bool) (string, bool) {
	if s == "" {
		return "", false
	}
	hasDot := strings.ContainsRune(s, '.')
	hasSpace := strings.IndexFunc(s, isGroupingSpace) >= 0
	if hasDot && hasSpace {
		return "", false
	}
	if !hasDot && !hasSpace {
		if !isAllASCIIDigits(s) {
			return "", false
		}
		return s, true
	}
	if hasDot {
		if !allowDotThousands {
			return "", false
		}
		groups := strings.Split(s, ".")
		return validateThousandsGroups(groups)
	}
	// Space-grouped thousands: must split on single grouping-space runes (no double spaces or leading/trailing spaces).
	var groups []string
	start := 0
	for i, r := range s {
		if isGroupingSpace(r) {
			groups = append(groups, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	groups = append(groups, s[start:])
	return validateThousandsGroups(groups)
}

func validateThousandsGroups(groups []string) (string, bool) {
	if len(groups) < 2 {
		return "", false
	}
	if len(groups[0]) < 1 || len(groups[0]) > 3 || !isAllASCIIDigits(groups[0]) {
		return "", false
	}
	var b strings.Builder
	b.WriteString(groups[0])
	for _, g := range groups[1:] {
		if len(g) != 3 || !isAllASCIIDigits(g) {
			return "", false
		}
		b.WriteString(g)
	}
	return b.String(), true
}

func canonicalizeSpanishNumberBody(body string) (string, bool) {
	if body == "" || len(body) > 64 {
		return "", false
	}
	commaCount := strings.Count(body, ",")
	if commaCount > 1 {
		return "", false
	}
	if commaCount == 1 {
		idx := strings.IndexByte(body, ',')
		intPart := body[:idx]
		fracPart := body[idx+1:]
		if !isAllASCIIDigits(fracPart) {
			return "", false
		}
		cleanInt, ok := parseSpanishIntPart(intPart, true)
		if !ok {
			return "", false
		}
		return cleanInt + "." + fracPart, true
	}

	dotCount := strings.Count(body, ".")
	if dotCount == 0 {
		return parseSpanishIntPart(body, false)
	}
	if dotCount == 1 {
		idx := strings.IndexByte(body, '.')
		intPart := body[:idx]
		fracPart := body[idx+1:]
		if !isAllASCIIDigits(fracPart) {
			return "", false
		}
		cleanInt, ok := parseSpanishIntPart(intPart, false)
		if !ok {
			return "", false
		}
		return cleanInt + "." + fracPart, true
	}
	// Multiple dots with no comma: only valid as strict dot-grouped thousands (e.g. "1.234.567").
	return parseSpanishIntPart(body, true)
}

func parseSpanishDecimal(raw string, unit expectedUnit) (*big.Rat, *float64, bool, bool) {
	if isMissingSentinel(raw) {
		return nil, nil, true, false
	}
	if !utf8.ValidString(raw) {
		return nil, nil, false, false
	}
	s := trimSpanishOuterSpace(raw)
	switch unit {
	case unitNone:
		if strings.ContainsAny(s, "%€") {
			return nil, nil, false, false
		}
	case unitPercent:
		if strings.HasSuffix(s, "%") {
			s = trimSpanishOuterSpace(strings.TrimSuffix(s, "%"))
		}
		if strings.ContainsAny(s, "%€") {
			return nil, nil, false, false
		}
	case unitEuro:
		if strings.HasSuffix(s, "€") {
			s = trimSpanishOuterSpace(strings.TrimSuffix(s, "€"))
		}
		if strings.ContainsAny(s, "%€") {
			return nil, nil, false, false
		}
	case unitAnySingle:
		if strings.HasSuffix(s, "€") {
			s = trimSpanishOuterSpace(strings.TrimSuffix(s, "€"))
		} else if strings.HasSuffix(s, "%") {
			s = trimSpanishOuterSpace(strings.TrimSuffix(s, "%"))
		}
		if strings.ContainsAny(s, "%€") {
			return nil, nil, false, false
		}
	}
	if s == "" {
		return nil, nil, false, false
	}

	sign := ""
	if s[0] == '-' || s[0] == '+' {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
		if s == "" {
			return nil, nil, false, false
		}
	}

	canonicalBody, ok := canonicalizeSpanishNumberBody(s)
	if !ok {
		return nil, nil, false, false
	}
	canonical := sign + canonicalBody
	rat, ok := new(big.Rat).SetString(canonical)
	if !ok {
		return nil, nil, false, false
	}
	v, err := strconv.ParseFloat(canonical, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, nil, false, false
	}
	if rat.Sign() != 0 && v == 0 {
		return nil, nil, false, false
	}
	if v == 0 {
		v = 0
	}
	return rat, &v, false, true
}

// ParseSpanishFloat parses Spanish or dot-decimal QEDU numeric, currency, and percentage strings
// (e.g. "13,34", "13.34", "12,62 €", "41 826,33 €", "94,92%", "0%") into a *float64.
// Rejects improper thousands grouping, mixed/double units ("13%€"), bad decimal ordering ("1,2.3"),
// and nonzero float64 underflow. Missing sentinels return (nil, false) and NEVER fabricate 0.0.
func ParseSpanishFloat(raw string) (*float64, bool) {
	_, v, _, ok := parseSpanishDecimal(raw, unitAnySingle)
	return v, ok
}

// ParseSpanishInt parses integer QEDU fields (e.g. "352", "1 250", "1.250") into a *int.
// Rejects malformed thousands grouping and decimals. Missing sentinels return (nil, false).
func ParseSpanishInt(raw string) (*int, bool) {
	if isMissingSentinel(raw) || !utf8.ValidString(raw) {
		return nil, false
	}
	s := trimSpanishOuterSpace(raw)
	if s == "" || len(s) > 64 {
		return nil, false
	}
	sign := ""
	if s[0] == '-' || s[0] == '+' {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
		if s == "" {
			return nil, false
		}
	}
	clean, ok := parseSpanishIntPart(s, true)
	if !ok {
		return nil, false
	}
	n, err := strconv.Atoi(sign + clean)
	if err != nil {
		return nil, false
	}
	return &n, true
}

func parseDomainCutoff(raw, fieldName string, warnings *[]string) (*float64, *big.Rat) {
	rat, val, missing, ok := parseSpanishDecimal(raw, unitNone)
	if missing {
		return nil, nil
	}
	if !ok || rat.Cmp(ratZero) < 0 || rat.Cmp(ratFourteen) > 0 {
		*warnings = append(*warnings, fmt.Sprintf("could not parse %s as a valid cutoff grade (0..14)", fieldName))
		return nil, nil
	}
	return val, rat
}

func parseDomainPercent(raw, fieldName string, warnings *[]string) *float64 {
	rat, val, missing, ok := parseSpanishDecimal(raw, unitPercent)
	if missing {
		return nil
	}
	if !ok || rat.Cmp(ratZero) < 0 || rat.Cmp(ratHundred) > 0 {
		*warnings = append(*warnings, fmt.Sprintf("could not parse %s as a valid percentage (0..100)", fieldName))
		return nil
	}
	return val
}

func parseDomainNonNegEuro(raw, fieldName string, warnings *[]string) *float64 {
	rat, val, missing, ok := parseSpanishDecimal(raw, unitEuro)
	if missing {
		return nil
	}
	if !ok || rat.Cmp(ratZero) < 0 {
		*warnings = append(*warnings, fmt.Sprintf("could not parse %s as a valid non-negative EUR amount", fieldName))
		return nil
	}
	return val
}

func parseDomainNonNegNumber(raw, fieldName string, warnings *[]string) *float64 {
	rat, val, missing, ok := parseSpanishDecimal(raw, unitNone)
	if missing {
		return nil
	}
	if !ok || rat.Cmp(ratZero) < 0 {
		*warnings = append(*warnings, fmt.Sprintf("could not parse %s as a valid non-negative number", fieldName))
		return nil
	}
	return val
}

func parseDomainPlaces(raw string, warnings *[]string) *int {
	if isMissingSentinel(raw) {
		return nil
	}
	n, ok := ParseSpanishInt(raw)
	if !ok || *n < 0 {
		*warnings = append(*warnings, "could not parse plazas as a valid non-negative integer")
		return nil
	}
	return n
}

// foldText normalizes free-text strings for accent-insensitive Spanish matching (NFC and NFD safe).
func foldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		switch r {
		case 'á', 'à', 'ä', 'â':
			b.WriteByte('a')
		case 'é', 'è', 'ë', 'ê':
			b.WriteByte('e')
		case 'í', 'ì', 'ï', 'î':
			b.WriteByte('i')
		case 'ó', 'ò', 'ö', 'ô':
			b.WriteByte('o')
		case 'ú', 'ù', 'ü', 'û':
			b.WriteByte('u')
		case 'ñ':
			b.WriteByte('n')
		case 'ç':
			b.WriteByte('c')
		default:
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// HasInvalidInputText reports whether s contains invalid UTF-8, any Unicode control character
// (C0, DEL, C1 including CSI U+009B), Unicode BiDi formatting controls, or line/paragraph separators.
func HasInvalidInputText(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
		if r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			return true
		}
	}
	return false
}

// IsValidCodeToken reports whether raw strictly matches ^[0-9A-Za-z_-]{1,32}$ without trimming.
func IsValidCodeToken(s string) bool {
	if len(s) == 0 || len(s) > maxCodeLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// NormalizeSearchLevel canonicalizes a level filter ("GRADO", "MASTER", "ALL").
func NormalizeSearchLevel(raw string) (string, error) {
	if HasInvalidInputText(raw) {
		return "", &ValidationError{Message: "invalid nivel: contains invalid UTF-8 or control characters"}
	}
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t == "" {
		return "GRADO", nil
	}
	switch t {
	case "GRADO", "MASTER", "ALL":
		return t, nil
	default:
		return "", &ValidationError{Message: fmt.Sprintf("invalid nivel %q: expected GRADO, MASTER, or ALL", raw)}
	}
}

// NormalizeInsertionLevel canonicalizes an optional labor insertion level assertion ("GRADO" or "MASTER").
// Returns "" when omitted so callers keep omitted level distinct from explicit "GRADO".
func NormalizeInsertionLevel(raw string) (string, error) {
	if HasInvalidInputText(raw) {
		return "", &ValidationError{Message: "invalid nivel: contains invalid UTF-8 or control characters"}
	}
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t == "" {
		return "", nil
	}
	switch t {
	case "GRADO", "MASTER":
		return t, nil
	default:
		return "", &ValidationError{Message: fmt.Sprintf("invalid nivel %q: expected GRADO or MASTER", raw)}
	}
}

// NormalizeCompareLevel canonicalizes a field-comparison level ("G" or "M"; also accepts "GRADO"/"MASTER").
func NormalizeCompareLevel(raw string) (string, error) {
	if HasInvalidInputText(raw) {
		return "", &ValidationError{Message: "invalid nivel: contains invalid UTF-8 or control characters"}
	}
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t == "" || t == "G" || t == "GRADO" {
		return "G", nil
	}
	if t == "M" || t == "MASTER" {
		return "M", nil
	}
	return "", &ValidationError{Message: fmt.Sprintf("invalid nivel %q: expected G or M", raw)}
}

// normalizeExactSpanishWord lowercases and folds ONLY Spanish acute accents on exact letters,
// preserving all punctuation and signs so coded enum tokens cannot be bypassed by punctuation.
func normalizeExactSpanishWord(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range strings.ToLower(trimmed) {
		switch r {
		case 'á':
			b.WriteByte('a')
		case 'é':
			b.WriteByte('e')
		case 'í':
			b.WriteByte('i')
		case 'ó':
			b.WriteByte('o')
		case 'ú':
			b.WriteByte('u')
		case '\u0301': // combining acute accent (NFD)
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeUniversityType canonicalizes a university ownership filter ("publica" or "privada").
// Uses exact token normalization (preserving punctuation) so "--publica" and "privada!" are rejected.
func NormalizeUniversityType(raw string) (string, error) {
	if HasInvalidInputText(raw) {
		return "", &ValidationError{Message: "invalid tipo: contains invalid UTF-8 or control characters"}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	switch normalizeExactSpanishWord(trimmed) {
	case "publica":
		return "publica", nil
	case "privada":
		return "privada", nil
	default:
		return "", &ValidationError{Message: fmt.Sprintf("invalid tipo %q: expected publica or privada", raw)}
	}
}

// NormalizeSearchSort canonicalizes a search sort key ("nota", "titulo", "universidad").
func NormalizeSearchSort(raw string) (string, error) {
	if HasInvalidInputText(raw) {
		return "", &ValidationError{Message: "invalid sort: contains invalid UTF-8 or control characters"}
	}
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return "nota", nil
	}
	switch t {
	case "nota", "titulo", "universidad":
		return t, nil
	default:
		return "", &ValidationError{Message: fmt.Sprintf("invalid sort %q: expected nota, titulo, or universidad", raw)}
	}
}

func validateSearchTextField(raw, fieldName string) error {
	if HasInvalidInputText(raw) {
		return &ValidationError{Message: fmt.Sprintf("invalid %s: must be valid UTF-8 without control characters", fieldName)}
	}
	if utf8.RuneCountInString(raw) > maxQueryLength {
		return &ValidationError{Message: fmt.Sprintf("invalid %s: must be <= %d characters", fieldName, maxQueryLength)}
	}
	if strings.TrimSpace(raw) == "" || foldText(raw) == "" {
		return &ValidationError{Message: fmt.Sprintf("invalid %s: must contain letters or digits", fieldName)}
	}
	return nil
}

// ValidateSearchOptions validates all degree search parameters before any network I/O.
func ValidateSearchOptions(query string, opts SearchOptions) error {
	if HasInvalidInputText(query) {
		return &ValidationError{Message: "invalid search query: must be valid UTF-8 without control characters"}
	}
	if utf8.RuneCountInString(query) > maxQueryLength {
		return &ValidationError{Message: fmt.Sprintf("invalid search query: must be <= %d characters without control characters", maxQueryLength)}
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" || foldText(trimmed) == "" {
		return &ValidationError{Message: "search query must contain letters or digits"}
	}
	if _, err := NormalizeSearchLevel(opts.Nivel); err != nil {
		return err
	}
	if opts.CCAA != "" {
		if err := validateSearchTextField(opts.CCAA, "ccaa filter"); err != nil {
			return err
		}
	}
	if opts.Provincia != "" {
		if err := validateSearchTextField(opts.Provincia, "provincia filter"); err != nil {
			return err
		}
	}
	if opts.Universidad != "" {
		if err := validateSearchTextField(opts.Universidad, "universidad filter"); err != nil {
			return err
		}
	}
	if opts.Tipo != "" {
		if _, err := NormalizeUniversityType(opts.Tipo); err != nil {
			return err
		}
	}
	if opts.MaxNotaExact != nil {
		if opts.MaxNotaExact.Cmp(ratZero) < 0 || opts.MaxNotaExact.Cmp(ratFourteen) > 0 {
			return &ValidationError{Message: fmt.Sprintf("invalid max-nota: must be between 0 and %.0f", maxCutoffGrade)}
		}
	} else if opts.MaxNota != nil {
		v := *opts.MaxNota
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxCutoffGrade {
			return &ValidationError{Message: fmt.Sprintf("invalid max-nota %v: must be between 0 and %.0f", v, maxCutoffGrade)}
		}
	}
	if _, err := NormalizeSearchSort(opts.Sort); err != nil {
		return err
	}
	if opts.Limit < 0 || opts.Limit > maxLimitValue {
		return &ValidationError{Message: fmt.Sprintf("invalid limit %d: must be between 0 and %d", opts.Limit, maxLimitValue)}
	}
	if opts.Offset < 0 || opts.Offset > maxOffsetValue {
		return &ValidationError{Message: fmt.Sprintf("invalid offset %d: must be between 0 and %d", opts.Offset, maxOffsetValue)}
	}
	return nil
}

// ValidateDegreeIDs validates the composite degree key (codTit, codCentro, codUniv) strictly
// on raw input strings (before any trimming) so whitespace-padded tokens are rejected.
func ValidateDegreeIDs(codTit, codCentro, codUniv string) error {
	if HasInvalidInputText(codTit) || !IsValidCodeToken(codTit) {
		return &ValidationError{Message: fmt.Sprintf("invalid codTit %q: expected ASCII alphanumeric code matching ^[0-9A-Za-z_-]{1,32}$", codTit)}
	}
	if HasInvalidInputText(codCentro) || !IsValidCodeToken(codCentro) {
		return &ValidationError{Message: fmt.Sprintf("invalid codCentro %q: expected ASCII alphanumeric code matching ^[0-9A-Za-z_-]{1,32}$", codCentro)}
	}
	if HasInvalidInputText(codUniv) || !IsValidCodeToken(codUniv) {
		return &ValidationError{Message: fmt.Sprintf("invalid codUniv %q: expected ASCII alphanumeric code matching ^[0-9A-Za-z_-]{1,32}$", codUniv)}
	}
	return nil
}

// ValidateInsertionOptions validates parameters for `action=detalleIn` before I/O.
func ValidateInsertionOptions(codTit, codCentro, codUniv, nivel, ambito string) error {
	if err := ValidateDegreeIDs(codTit, codCentro, codUniv); err != nil {
		return err
	}
	if _, err := NormalizeInsertionLevel(nivel); err != nil {
		return err
	}
	if ambito != "" {
		if HasInvalidInputText(ambito) || !IsValidCodeToken(ambito) {
			return &ValidationError{Message: fmt.Sprintf("invalid ambito %q: expected ASCII alphanumeric code matching ^[0-9A-Za-z_-]{1,32}$", ambito)}
		}
	}
	return nil
}

// ValidateCompareField validates parameters for `action=detalleAmb` before I/O.
func ValidateCompareField(ambito, nivel string) error {
	if HasInvalidInputText(ambito) || !IsValidCodeToken(ambito) {
		return &ValidationError{Message: fmt.Sprintf("invalid ambito %q: expected ASCII alphanumeric code matching ^[0-9A-Za-z_-]{1,32}$", ambito)}
	}
	if _, err := NormalizeCompareLevel(nivel); err != nil {
		return err
	}
	return nil
}

func mapModalityCode(code string) string {
	switch strings.TrimSpace(code) {
	case "1":
		return "Presencial"
	case "2":
		return "Semi/No presencial"
	case "4", "-1":
		return "Varias modalidades"
	default:
		return strings.TrimSpace(code)
	}
}

// parseForeignLanguage strictly maps QEDU foreign-language indicators ("0"/"1"/"no"/"si"/"sí")
// without stripping signs or punctuation, leaving unknown values like "-1", "-0", "0%" nil.
func parseForeignLanguage(raw string) *bool {
	switch normalizeExactSpanishWord(raw) {
	case "1", "si":
		v := true
		return &v
	case "0", "no":
		v := false
		return &v
	default:
		return nil
	}
}

func normalizeUniversityTypeValue(raw string) string {
	switch normalizeExactSpanishWord(raw) {
	case "publica":
		return "publica"
	case "privada":
		return "privada"
	default:
		return ""
	}
}

func normalizeTarjetaRow(r rawTarjeta, expectedNivel string) (DegreeSummary, error) {
	codTit := strings.TrimSpace(r.CodTitula)
	codCentro := strings.TrimSpace(r.CodCentro)
	codUniv := strings.TrimSpace(r.CodUniv)
	title := strings.TrimSpace(r.Titulacion)
	univ := strings.TrimSpace(r.NombreUniversidad)
	level := strings.ToUpper(strings.TrimSpace(r.Nivel))

	if codTit == "" || codCentro == "" || codUniv == "" || title == "" || univ == "" || level == "" {
		return DegreeSummary{}, &UpstreamError{Message: "QEDU search endpoint returned row missing required identity fields"}
	}
	switch expectedNivel {
	case "GRADO", "MASTER":
		if level != expectedNivel {
			return DegreeSummary{}, &UpstreamError{Message: fmt.Sprintf("QEDU search endpoint returned unexpected level %q for %s query", level, expectedNivel)}
		}
	case "ALL":
		if level != "GRADO" && level != "MASTER" {
			return DegreeSummary{}, &UpstreamError{Message: fmt.Sprintf("QEDU search endpoint returned unexpected level %q for ALL query", level)}
		}
	}

	var warnings []string
	cutoff, cutoffRat := parseDomainCutoff(r.NotaCorte, "notaCorte", &warnings)
	univRaw := strings.TrimSpace(r.TipoUniversidad)
	modCode := strings.TrimSpace(r.Modalidad)
	langRaw := strings.TrimSpace(r.IdiomaExtranjero)

	return DegreeSummary{
		CodTit:             codTit,
		CodCentro:          codCentro,
		CodUniv:            codUniv,
		Title:              title,
		Level:              level,
		University:         univ,
		UniversityType:     normalizeUniversityTypeValue(univRaw),
		UniversityTypeRaw:  univRaw,
		Center:             strings.TrimSpace(r.NombreCentro),
		CenterType:         strings.TrimSpace(r.TipoCentro),
		CCAA:               strings.TrimSpace(r.CCAA),
		Province:           strings.TrimSpace(r.Provincia),
		ProvinceCode:       strings.TrimSpace(r.CodProvi),
		AcademicYear:       strings.TrimSpace(r.Anio),
		CutoffGrade:        cutoff,
		CutoffGradeRaw:     strings.TrimSpace(r.NotaCorte),
		Modality:           mapModalityCode(modCode),
		ModalityCode:       modCode,
		ForeignLanguage:    parseForeignLanguage(langRaw),
		ForeignLanguageRaw: langRaw,
		Warnings:           warnings,
		cutoffExact:        cutoffRat,
	}, nil
}

type compiledSearchFilter struct {
	ccaaFold string
	provFold string
	univFold string
	tipoNorm string
	maxRat   *big.Rat
}

func compileSearchFilter(opts SearchOptions) compiledSearchFilter {
	tipoNorm, _ := NormalizeUniversityType(opts.Tipo)
	var maxRat *big.Rat
	if opts.MaxNotaExact != nil {
		maxRat = opts.MaxNotaExact
	} else if opts.MaxNota != nil {
		maxRat = new(big.Rat).SetFloat64(*opts.MaxNota)
	}
	return compiledSearchFilter{
		ccaaFold: foldText(opts.CCAA),
		provFold: foldText(opts.Provincia),
		univFold: foldText(opts.Universidad),
		tipoNorm: tipoNorm,
		maxRat:   maxRat,
	}
}

func (f compiledSearchFilter) matches(item DegreeSummary) bool {
	if f.ccaaFold != "" && !strings.Contains(foldText(item.CCAA), f.ccaaFold) {
		return false
	}
	if f.provFold != "" && !strings.Contains(foldText(item.Province), f.provFold) {
		return false
	}
	if f.univFold != "" && !strings.Contains(foldText(item.University), f.univFold) {
		return false
	}
	if f.tipoNorm != "" && item.UniversityType != f.tipoNorm {
		return false
	}
	if f.maxRat != nil {
		if item.cutoffExact == nil || item.cutoffExact.Cmp(f.maxRat) > 0 {
			return false
		}
	}
	return true
}

func sortDegrees(matched []DegreeSummary, sortKey string) {
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		switch sortKey {
		case "titulo":
			ta, tb := foldText(a.Title), foldText(b.Title)
			if ta != tb {
				return ta < tb
			}
			ua, ub := foldText(a.University), foldText(b.University)
			if ua != ub {
				return ua < ub
			}
		case "universidad":
			ua, ub := foldText(a.University), foldText(b.University)
			if ua != ub {
				return ua < ub
			}
			ta, tb := foldText(a.Title), foldText(b.Title)
			if ta != tb {
				return ta < tb
			}
		default: // "nota" — highest numeric cutoff grade first, nil cutoffs last
			aHas, bHas := a.cutoffExact != nil, b.cutoffExact != nil
			if aHas != bHas {
				return aHas
			}
			if aHas && bHas {
				if cmp := a.cutoffExact.Cmp(b.cutoffExact); cmp != 0 {
					return cmp > 0
				}
			}
			ta, tb := foldText(a.Title), foldText(b.Title)
			if ta != tb {
				return ta < tb
			}
			ua, ub := foldText(a.University), foldText(b.University)
			if ua != ub {
				return ua < ub
			}
		}
		if a.CodTit != b.CodTit {
			return a.CodTit < b.CodTit
		}
		if a.CodUniv != b.CodUniv {
			return a.CodUniv < b.CodUniv
		}
		return a.CodCentro < b.CodCentro
	})
}

func normalizeDetail(codTit, codCentro, codUniv string, r rawDetalle, modeledCount int) (*DegreeDetail, error) {
	title := strings.TrimSpace(r.Titulacion)
	if modeledCount == 0 || title == "" {
		return nil, &UpstreamError{Message: "QEDU detail endpoint returned object missing required titulacion field"}
	}
	var warnings []string
	places := parseDomainPlaces(r.Plazas, &warnings)
	credits := parseDomainNonNegNumber(r.Creditos, "creditos", &warnings)
	price := parseDomainNonNegEuro(r.Precio, "precio", &warnings)
	cutoff, _ := parseDomainCutoff(r.NotaCorte, "notaCorte", &warnings)
	prevCutoff, _ := parseDomainCutoff(r.NotaCorteAnt, "notaCorteAnt", &warnings)
	admission, _ := parseDomainCutoff(r.NotaAdmision, "notaAdmision", &warnings)
	affil := parseDomainPercent(r.Tasas, "tasas", &warnings)
	univRaw := strings.TrimSpace(r.TipoUniversidad)
	langRaw := strings.TrimSpace(r.IdiomaExtranjero)

	return &DegreeDetail{
		CodTit:                 codTit,
		CodCentro:              codCentro,
		CodUniv:                codUniv,
		Title:                  title,
		Level:                  strings.ToUpper(strings.TrimSpace(r.Nivel)),
		FieldCode:              strings.TrimSpace(r.Ambito),
		University:             strings.TrimSpace(r.NombreUniversidad),
		UniversityType:         normalizeUniversityTypeValue(univRaw),
		UniversityTypeRaw:      univRaw,
		Center:                 strings.TrimSpace(r.NombreCentro),
		CenterType:             strings.TrimSpace(r.TipoCentro),
		CCAA:                   strings.TrimSpace(r.CCAA),
		Province:               strings.TrimSpace(r.Provincia),
		Modality:               strings.TrimSpace(r.Modalidad),
		ForeignLanguage:        parseForeignLanguage(langRaw),
		ForeignLanguageRaw:     langRaw,
		Places:                 places,
		PlacesRaw:              strings.TrimSpace(r.Plazas),
		Credits:                credits,
		CreditsRaw:             strings.TrimSpace(r.Creditos),
		PricePerCreditEUR:      price,
		PricePerCreditRaw:      strings.TrimSpace(r.Precio),
		CutoffGrade:            cutoff,
		CutoffGradeRaw:         strings.TrimSpace(r.NotaCorte),
		PreviousCutoffGrade:    prevCutoff,
		PreviousCutoffGradeRaw: strings.TrimSpace(r.NotaCorteAnt),
		AdmissionGrade:         admission,
		AdmissionGradeRaw:      strings.TrimSpace(r.NotaAdmision),
		AffiliationRatePct:     affil,
		AffiliationRateRaw:     strings.TrimSpace(r.Tasas),
		AcademicYear:           strings.TrimSpace(r.AnioActual),
		PreviousAcademicYear:   strings.TrimSpace(r.AnioAnterior),
		URL:                    strings.TrimSpace(r.Enlace),
		Warnings:               warnings,
		Source:                 sourceQEDU,
	}, nil
}

func normalizeInsertion(codTit, codCentro, codUniv, level, fieldCode string, r rawDetalleIn, modeledCount int) (*LaborInsertion, error) {
	affRaw := strings.TrimSpace(r.TasaAfiliacion)
	selfRaw := strings.TrimSpace(r.PorcentajeAutonomos)
	permRaw := strings.TrimSpace(r.PorcentajeIndefinidos)
	cotRaw := strings.TrimSpace(r.PorcentajeCotizacion)
	baseRaw := strings.TrimSpace(r.BaseMedia)
	if modeledCount == 0 || (affRaw == "" && selfRaw == "" && permRaw == "" && cotRaw == "" && baseRaw == "") {
		return nil, &UpstreamError{Message: "QEDU insertion endpoint returned object missing required labor insertion fields"}
	}
	var warnings []string
	aff := parseDomainPercent(affRaw, "tasaAfiliacion", &warnings)
	self := parseDomainPercent(selfRaw, "porcentajeAutonomos", &warnings)
	perm := parseDomainPercent(permRaw, "porcentajeIndefinidos", &warnings)
	cot := parseDomainPercent(cotRaw, "porcentajeCotizacion", &warnings)
	base := parseDomainNonNegEuro(baseRaw, "baseMedia", &warnings)

	return &LaborInsertion{
		CodTit:                         codTit,
		CodCentro:                      codCentro,
		CodUniv:                        codUniv,
		Level:                          level,
		FieldCode:                      fieldCode,
		AffiliationRatePct:             aff,
		AffiliationRateRaw:             affRaw,
		SelfEmployedPct:                self,
		SelfEmployedRaw:                selfRaw,
		PermanentContractPct:           perm,
		PermanentContractRaw:           permRaw,
		UniversityContributionGroupPct: cot,
		UniversityContributionGroupRaw: cotRaw,
		ContributionBaseEUR:            base,
		ContributionBaseRaw:            baseRaw,
		Warnings:                       warnings,
		ScopeNote:                      InsertionScopeNote,
		TerminologyNote:                ContributionBaseNote,
		Source:                         sourceQEDU,
	}, nil
}

func normalizeFieldComparisonRow(r rawDetalleAmb, modeledCount int) (FieldComparisonRow, string, error) {
	sex := strings.TrimSpace(r.Sexo)
	if modeledCount == 0 || sex == "" {
		return FieldComparisonRow{}, "", &UpstreamError{Message: "QEDU field comparison endpoint returned row missing required sexo field"}
	}
	affRaw := strings.TrimSpace(r.TasaAfiliacion)
	selfRaw := strings.TrimSpace(r.PorcentajeAutonomos)
	cotRaw := strings.TrimSpace(r.PorcentajeCotizacion)
	baseRaw := strings.TrimSpace(r.BaseMedia)

	var warnings []string
	aff := parseDomainPercent(affRaw, "tasaAfiliacion", &warnings)
	self := parseDomainPercent(selfRaw, "porcentajeAutonomos", &warnings)
	cot := parseDomainPercent(cotRaw, "porcentajeCotizacion", &warnings)
	base := parseDomainNonNegEuro(baseRaw, "baseMedia", &warnings)

	return FieldComparisonRow{
		Sex:                            sex,
		AffiliationRatePct:             aff,
		AffiliationRateRaw:             affRaw,
		SelfEmployedPct:                self,
		SelfEmployedRaw:                selfRaw,
		UniversityContributionGroupPct: cot,
		UniversityContributionGroupRaw: cotRaw,
		ContributionBaseEUR:            base,
		ContributionBaseRaw:            baseRaw,
		Warnings:                       warnings,
	}, strings.TrimSpace(r.Ambito), nil
}
