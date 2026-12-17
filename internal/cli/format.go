package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/AbrahamCete/qedu-cli/internal/qedu"
)

// sanitizeText removes ANSI escape sequences (CSI/OSC/ESC), ASCII/C1 control chars,
// Unicode BiDi overrides/isolates/marks, and Unicode line/paragraph separators.
func sanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			if i+1 < len(runes) {
				next := runes[i+1]
				if next == '[' {
					i += 2
					for i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e) {
						i++
					}
					continue
				}
				if next == ']' {
					i += 2
					for i < len(runes) {
						if runes[i] == 0x07 {
							break
						}
						if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
							i++
							break
						}
						i++
					}
					continue
				}
				i++
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		if r == 0x061c || r == 0x200e || r == 0x200f ||
			(r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) ||
			r == 0x2028 || r == 0x2029 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(escapeJSONDisplayControls(buf.Bytes()))
	return err
}

func fallbackDash(s string) string {
	c := sanitizeText(strings.TrimSpace(s))
	if c == "" {
		return "-"
	}
	return c
}

func formatFloat(v *float64, raw, suffix string) string {
	if v == nil {
		if r := sanitizeText(strings.TrimSpace(raw)); r != "" {
			return r
		}
		return "N/D"
	}
	return fmt.Sprintf("%.2f%s", *v, suffix)
}

func formatInt(v *int, raw string) string {
	if v == nil {
		if r := sanitizeText(strings.TrimSpace(raw)); r != "" {
			return r
		}
		return "N/D"
	}
	return fmt.Sprintf("%d", *v)
}

func formatBool(v *bool, raw string) string {
	if v == nil {
		return fallbackDash(raw)
	}
	if *v {
		return "Yes"
	}
	return "No"
}

func renderSearchHuman(w io.Writer, res *qedu.SearchResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "QEDU Search — %q [%s] (showing %d of %d matching, %d upstream; offset=%d sort=%s)\n",
		sanitizeText(res.Query), sanitizeText(res.Nivel), res.Count, res.TotalMatching, res.UpstreamTotal, res.Offset, sanitizeText(res.Sort))
	if len(res.Results) == 0 {
		fmt.Fprintln(&buf, "No degrees match the current query and filters.")
		_, err := w.Write(buf.Bytes())
		return err
	}
	fmt.Fprintf(&buf, "%-6s  %-7s  %-38s  %-30s  %-14s  %-8s  %s\n",
		"CUTOFF", "LEVEL", "TITLE", "UNIVERSITY", "PROVINCE", "TYPE", "IDS (tit/centro/univ)")
	for _, d := range res.Results {
		fmt.Fprintf(&buf, "%-6s  %-7s  %-38s  %-30s  %-14s  %-8s  %s/%s/%s\n",
			formatFloat(d.CutoffGrade, d.CutoffGradeRaw, ""),
			truncate(sanitizeText(d.Level), 7),
			truncate(sanitizeText(d.Title), 38),
			truncate(sanitizeText(d.University), 30),
			truncate(fallbackDash(d.Province), 14),
			truncate(fallbackDash(d.UniversityTypeRaw), 8),
			sanitizeText(d.CodTit),
			sanitizeText(d.CodCentro),
			sanitizeText(d.CodUniv),
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderDetailHuman(w io.Writer, d *qedu.DegreeDetail) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s [%s]\n", sanitizeText(d.Title), sanitizeText(d.Level))
	fmt.Fprintf(&buf, "University:      %s (%s)\n", fallbackDash(d.University), fallbackDash(d.UniversityTypeRaw))
	fmt.Fprintf(&buf, "Center:          %s (%s)\n", fallbackDash(d.Center), fallbackDash(d.CenterType))
	fmt.Fprintf(&buf, "Location:        %s, %s\n", fallbackDash(d.Province), fallbackDash(d.CCAA))
	fmt.Fprintf(&buf, "Modality:        %s | Foreign language: %s\n", fallbackDash(d.Modality), formatBool(d.ForeignLanguage, d.ForeignLanguageRaw))
	fmt.Fprintf(&buf, "IDs:             tit=%s centro=%s univ=%s ambito=%s\n",
		sanitizeText(d.CodTit), sanitizeText(d.CodCentro), sanitizeText(d.CodUniv), fallbackDash(d.FieldCode))
	fmt.Fprintf(&buf, "Places / ECTS:   %s places | %s ECTS | Price/credit: %s\n",
		formatInt(d.Places, d.PlacesRaw), formatFloat(d.Credits, d.CreditsRaw, ""), formatFloat(d.PricePerCreditEUR, d.PricePerCreditRaw, " EUR"))
	fmt.Fprintf(&buf, "Cutoff grade:    %s (%s) | Previous: %s (%s) | Admission: %s\n",
		formatFloat(d.CutoffGrade, d.CutoffGradeRaw, ""), fallbackDash(d.AcademicYear),
		formatFloat(d.PreviousCutoffGrade, d.PreviousCutoffGradeRaw, ""), fallbackDash(d.PreviousAcademicYear),
		formatFloat(d.AdmissionGrade, d.AdmissionGradeRaw, ""))
	fmt.Fprintf(&buf, "Affiliation:     %s\n", formatFloat(d.AffiliationRatePct, d.AffiliationRateRaw, "%"))
	if d.URL != "" {
		fmt.Fprintf(&buf, "URL:             %s\n", sanitizeText(d.URL))
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderInsertionHuman(w io.Writer, ins *qedu.LaborInsertion) error {
	var buf bytes.Buffer
	header := fmt.Sprintf("QEDU Labor Insertion — tit=%s centro=%s univ=%s [%s]",
		sanitizeText(ins.CodTit), sanitizeText(ins.CodCentro), sanitizeText(ins.CodUniv), sanitizeText(ins.Level))
	if ins.FieldCode != "" {
		header += fmt.Sprintf(" ambito=%s", sanitizeText(ins.FieldCode))
	}
	fmt.Fprintln(&buf, header)
	fmt.Fprintf(&buf, "Social Security affiliation rate:      %s\n", formatFloat(ins.AffiliationRatePct, ins.AffiliationRateRaw, "%"))
	fmt.Fprintf(&buf, "Self-employed (autónomos):             %s\n", formatFloat(ins.SelfEmployedPct, ins.SelfEmployedRaw, "%"))
	fmt.Fprintf(&buf, "Permanent contract (indefinidos):      %s\n", formatFloat(ins.PermanentContractPct, ins.PermanentContractRaw, "%"))
	fmt.Fprintf(&buf, "University contribution group:         %s\n", formatFloat(ins.UniversityContributionGroupPct, ins.UniversityContributionGroupRaw, "%"))
	fmt.Fprintf(&buf, "Mean contribution base (EUR/year):     %s\n", formatFloat(ins.ContributionBaseEUR, ins.ContributionBaseRaw, " EUR"))
	if ins.ScopeNote != "" {
		fmt.Fprintf(&buf, "Scope: %s\n", sanitizeText(ins.ScopeNote))
	}
	fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(ins.TerminologyNote))
	_, err := w.Write(buf.Bytes())
	return err
}

func renderCompareHuman(w io.Writer, cmp *qedu.FieldComparison) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "QEDU Field Comparison — %s (ambito=%s, %s)\n",
		fallbackDash(cmp.FieldName), sanitizeText(cmp.FieldCode), sanitizeText(cmp.LevelLabel))
	fmt.Fprintf(&buf, "%-14s  %12s  %12s  %16s  %24s\n",
		"SEX", "AFFILIATION", "SELF-EMP", "UNIV COT. GROUP", "MEAN CONTRIBUTION BASE")
	for _, r := range cmp.Rows {
		fmt.Fprintf(&buf, "%-14s  %12s  %12s  %16s  %24s\n",
			truncate(fallbackDash(r.Sex), 14),
			formatFloat(r.AffiliationRatePct, r.AffiliationRateRaw, "%"),
			formatFloat(r.SelfEmployedPct, r.SelfEmployedRaw, "%"),
			formatFloat(r.UniversityContributionGroupPct, r.UniversityContributionGroupRaw, "%"),
			formatFloat(r.ContributionBaseEUR, r.ContributionBaseRaw, " EUR"),
		)
	}
	fmt.Fprintf(&buf, "Note: %s\n", sanitizeText(cmp.TerminologyNote))
	_, err := w.Write(buf.Bytes())
	return err
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
