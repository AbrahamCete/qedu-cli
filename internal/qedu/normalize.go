package qedu

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxQueryLength = 200
	maxCodeLength  = 32
	maxLimitValue  = 5000
	maxOffsetValue = 100000
	maxCutoffGrade = 14.0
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

// ParseSpanishFloat parses Spanish or dot-decimal QEDU numeric, currency, and percentage strings
// (e.g. "13,34", "13.34", "12,62 €", "41 826,33 €", "94,92%", "0%") into a *float64.
// Missing sentinels ("N/D", "N/A", "NC", "", "-") return (nil, false) and NEVER fabricate 0.0.
func ParseSpanishFloat(raw string) (*float64, bool) {
	if isMissingSentinel(raw) {
		return nil, false
	}
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "€")
	s = strings.TrimSuffix(s, "%")
	s = strings.TrimSpace(s)

	// Strip ASCII spaces, NBSP (\u00a0), and narrow NBSP (\u202f) used as thousands separators.
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == ' ' || r == '\u00a0' || r == '\u202f' || r == '\t' {
			continue
		}
		b.WriteRune(r)
	}
	clean := b.String()
	if clean == "" {
		return nil, false
	}

	// Normalize Spanish thousands/decimal separators:
	// - If both '.' and ',' appear, '.' is thousands separator and ',' is decimal (e.g. "41.826,33").
	// - If only ',' appears, ',' is decimal (e.g. "13,34", "41826,33").
	// - If only '.' appears, keep '.' as decimal (e.g. "13.34" returned by action=tarjeta).
	if strings.ContainsRune(clean, ',') {
		clean = strings.ReplaceAll(clean, ".", "")
		clean = strings.ReplaceAll(clean, ",", ".")
	}

	// Reject non-numeric literals like "NaN" or "Inf" before ParseFloat.
	for i, r := range clean {
		if (r >= '0' && r <= '9') || r == '.' {
			continue
		}
		if i == 0 && (r == '-' || r == '+') {
			continue
		}
		return nil, false
	}

	v, err := strconv.ParseFloat(clean, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, false
	}
	return &v, true
}

// ParseSpanishInt parses integer QEDU fields (e.g. "352", "1 250") into a *int.
// Missing sentinels return (nil, false) without fabricating 0.
func ParseSpanishInt(raw string) (*int, bool) {
	if isMissingSentinel(raw) {
		return nil, false
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == ' ' || r == '\u00a0' || r == '\u202f' || r == '\t' {
			continue
		}
		b.WriteRune(r)
	}
	clean := b.String()
	if clean == "" {
		return nil, false
	}
	for i, r := range clean {
		if r >= '0' && r <= '9' {
			continue
		}
		if i == 0 && (r == '-' || r == '+') {
			continue
		}
		return nil, false
	}
	n, err := strconv.Atoi(clean)
	if err != nil {
		return nil, false
	}
	return &n, true
}

// foldText normalizes strings for accent-insensitive Spanish matching (NFC and NFD safe).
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

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isValidCodeToken(s string) bool {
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

// NormalizeInsertionLevel canonicalizes a labor insertion level ("GRADO" or "MASTER").
func NormalizeInsertionLevel(raw string) (string, error) {
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t == "" {
		return "GRADO", nil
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
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t == "" || t == "G" || t == "GRADO" {
		return "G", nil
	}
	if t == "M" || t == "MASTER" {
		return "M", nil
	}
	return "", &ValidationError{Message: fmt.Sprintf("invalid nivel %q: expected G or M", raw)}
}

// NormalizeUniversityType canonicalizes a university type filter ("publica" or "privada").
func NormalizeUniversityType(raw string) (string, error) {
	f := foldText(raw)
	if f == "" {
		if strings.TrimSpace(raw) != "" {
			return "", &ValidationError{Message: fmt.Sprintf("invalid tipo %q: expected publica or privada", raw)}
		}
		return "", nil
	}
	switch f {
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

// ValidateSearchOptions validates all degree search parameters before any network I/O.
func ValidateSearchOptions(query string, opts SearchOptions) error {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" || foldText(trimmed) == "" {
		return &ValidationError{Message: "search query must contain letters or digits"}
	}
	if len(trimmed) > maxQueryLength || hasControlChars(trimmed) {
		return &ValidationError{Message: fmt.Sprintf("invalid search query: must be <= %d characters without control characters", maxQueryLength)}
	}
	if _, err := NormalizeSearchLevel(opts.Nivel); err != nil {
		return err
	}
	if opts.CCAA != "" && (foldText(opts.CCAA) == "" || hasControlChars(opts.CCAA)) {
		return &ValidationError{Message: fmt.Sprintf("invalid ccaa filter %q: must contain letters or digits", opts.CCAA)}
	}
	if opts.Provincia != "" && (foldText(opts.Provincia) == "" || hasControlChars(opts.Provincia)) {
		return &ValidationError{Message: fmt.Sprintf("invalid provincia filter %q: must contain letters or digits", opts.Provincia)}
	}
	if opts.Universidad != "" && (foldText(opts.Universidad) == "" || hasControlChars(opts.Universidad)) {
		return &ValidationError{Message: fmt.Sprintf("invalid universidad filter %q: must contain letters or digits", opts.Universidad)}
	}
	if opts.Tipo != "" {
		if _, err := NormalizeUniversityType(opts.Tipo); err != nil {
			return err
		}
	}
	if opts.MaxNota != nil {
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

// ValidateDegreeIDs validates the composite degree key (codTit, codCentro, codUniv) before I/O.
func ValidateDegreeIDs(codTit, codCentro, codUniv string) error {
	t := strings.TrimSpace(codTit)
	c := strings.TrimSpace(codCentro)
	u := strings.TrimSpace(codUniv)
	if !isValidCodeToken(t) {
		return &ValidationError{Message: fmt.Sprintf("invalid codTit %q: expected non-empty ASCII alphanumeric code", codTit)}
	}
	if !isValidCodeToken(c) {
		return &ValidationError{Message: fmt.Sprintf("invalid codCentro %q: expected non-empty ASCII alphanumeric code", codCentro)}
	}
	if !isValidCodeToken(u) {
		return &ValidationError{Message: fmt.Sprintf("invalid codUniv %q: expected non-empty ASCII alphanumeric code", codUniv)}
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
	if amb := strings.TrimSpace(ambito); amb != "" && !isValidCodeToken(amb) {
		return &ValidationError{Message: fmt.Sprintf("invalid ambito %q: expected ASCII alphanumeric code", ambito)}
	}
	return nil
}

// ValidateCompareField validates parameters for `action=detalleAmb` before I/O.
func ValidateCompareField(ambito, nivel string) error {
	if !isValidCodeToken(strings.TrimSpace(ambito)) {
		return &ValidationError{Message: fmt.Sprintf("invalid ambito %q: expected non-empty ASCII alphanumeric code", ambito)}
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

func parseForeignLanguage(raw string) *bool {
	switch foldText(raw) {
	case "1", "si", "yes", "true":
		v := true
		return &v
	case "0", "no", "false":
		v := false
		return &v
	default:
		return nil
	}
}

func normalizeUniversityTypeValue(raw string) string {
	switch foldText(raw) {
	case "publica":
		return "publica"
	case "privada":
		return "privada"
	default:
		return ""
	}
}

func normalizeTarjetas(raw []rawTarjeta) []DegreeSummary {
	out := make([]DegreeSummary, 0, len(raw))
	for _, r := range raw {
		cutoff, _ := ParseSpanishFloat(r.NotaCorte)
		univRaw := strings.TrimSpace(r.TipoUniversidad)
		modCode := strings.TrimSpace(r.Modalidad)
		langRaw := strings.TrimSpace(r.IdiomaExtranjero)
		out = append(out, DegreeSummary{
			CodTit:             strings.TrimSpace(r.CodTitula),
			CodCentro:          strings.TrimSpace(r.CodCentro),
			CodUniv:            strings.TrimSpace(r.CodUniv),
			Title:              strings.TrimSpace(r.Titulacion),
			Level:              strings.ToUpper(strings.TrimSpace(r.Nivel)),
			University:         strings.TrimSpace(r.NombreUniversidad),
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
		})
	}
	return out
}

func filterAndSortDegrees(items []DegreeSummary, opts SearchOptions, sortKey string) []DegreeSummary {
	ccaaFold := foldText(opts.CCAA)
	provFold := foldText(opts.Provincia)
	univFold := foldText(opts.Universidad)
	tipoNorm, _ := NormalizeUniversityType(opts.Tipo)

	matched := make([]DegreeSummary, 0, len(items))
	for _, item := range items {
		if ccaaFold != "" && !strings.Contains(foldText(item.CCAA), ccaaFold) {
			continue
		}
		if provFold != "" && !strings.Contains(foldText(item.Province), provFold) {
			continue
		}
		if univFold != "" && !strings.Contains(foldText(item.University), univFold) {
			continue
		}
		if tipoNorm != "" && item.UniversityType != tipoNorm {
			continue
		}
		if opts.MaxNota != nil {
			if item.CutoffGrade == nil || *item.CutoffGrade > *opts.MaxNota {
				continue
			}
		}
		matched = append(matched, item)
	}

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
			aHas, bHas := a.CutoffGrade != nil, b.CutoffGrade != nil
			if aHas != bHas {
				return aHas
			}
			if aHas && bHas && *a.CutoffGrade != *b.CutoffGrade {
				return *a.CutoffGrade > *b.CutoffGrade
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

	return matched
}

func normalizeDetail(codTit, codCentro, codUniv string, r rawDetalle) (*DegreeDetail, error) {
	title := strings.TrimSpace(r.Titulacion)
	if title == "" {
		return nil, &NotFoundError{Message: fmt.Sprintf("degree not found for codTit=%s codCentro=%s codUniv=%s", codTit, codCentro, codUniv)}
	}
	places, _ := ParseSpanishInt(r.Plazas)
	credits, _ := ParseSpanishFloat(r.Creditos)
	price, _ := ParseSpanishFloat(r.Precio)
	cutoff, _ := ParseSpanishFloat(r.NotaCorte)
	prevCutoff, _ := ParseSpanishFloat(r.NotaCorteAnt)
	admission, _ := ParseSpanishFloat(r.NotaAdmision)
	affil, _ := ParseSpanishFloat(r.Tasas)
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
		Source:                 sourceQEDU,
	}, nil
}

func normalizeInsertion(codTit, codCentro, codUniv, level, fieldCode string, r rawDetalleIn) (*LaborInsertion, error) {
	affRaw := strings.TrimSpace(r.TasaAfiliacion)
	selfRaw := strings.TrimSpace(r.PorcentajeAutonomos)
	permRaw := strings.TrimSpace(r.PorcentajeIndefinidos)
	cotRaw := strings.TrimSpace(r.PorcentajeCotizacion)
	baseRaw := strings.TrimSpace(r.BaseMedia)
	if affRaw == "" && selfRaw == "" && permRaw == "" && cotRaw == "" && baseRaw == "" {
		return nil, &NotFoundError{Message: fmt.Sprintf("labor insertion data not available for codTit=%s codCentro=%s codUniv=%s", codTit, codCentro, codUniv)}
	}
	aff, _ := ParseSpanishFloat(affRaw)
	self, _ := ParseSpanishFloat(selfRaw)
	perm, _ := ParseSpanishFloat(permRaw)
	cot, _ := ParseSpanishFloat(cotRaw)
	base, _ := ParseSpanishFloat(baseRaw)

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
		TerminologyNote:                ContributionBaseNote,
		Source:                         sourceQEDU,
	}, nil
}

func normalizeFieldComparison(fieldCode, level string, raw []rawDetalleAmb) (*FieldComparison, error) {
	if len(raw) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("field comparison data not available for ambito=%s nivel=%s", fieldCode, level)}
	}
	levelLabel := "GRADO"
	if level == "M" {
		levelLabel = "MASTER"
	}
	var fieldName string
	rows := make([]FieldComparisonRow, 0, len(raw))
	for _, r := range raw {
		if fieldName == "" {
			fieldName = strings.TrimSpace(r.Ambito)
		}
		affRaw := strings.TrimSpace(r.TasaAfiliacion)
		selfRaw := strings.TrimSpace(r.PorcentajeAutonomos)
		cotRaw := strings.TrimSpace(r.PorcentajeCotizacion)
		baseRaw := strings.TrimSpace(r.BaseMedia)

		aff, _ := ParseSpanishFloat(affRaw)
		self, _ := ParseSpanishFloat(selfRaw)
		cot, _ := ParseSpanishFloat(cotRaw)
		base, _ := ParseSpanishFloat(baseRaw)

		rows = append(rows, FieldComparisonRow{
			Sex:                            strings.TrimSpace(r.Sexo),
			AffiliationRatePct:             aff,
			AffiliationRateRaw:             affRaw,
			SelfEmployedPct:                self,
			SelfEmployedRaw:                selfRaw,
			UniversityContributionGroupPct: cot,
			UniversityContributionGroupRaw: cotRaw,
			ContributionBaseEUR:            base,
			ContributionBaseRaw:            baseRaw,
		})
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
