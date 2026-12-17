package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/qedu-cli/internal/qedu"
)

const (
	defaultCommandTimeout = 25 * time.Second
	defaultSearchLimit    = 20
)

// App encapsulates CLI dependencies for testable execution.
type App struct {
	Version string
	Client  *qedu.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *qedu.Client, in io.Reader, out io.Writer) error
}

// Run executes the CLI command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = qedu.NewClient()
	}
	if a.Version == "" {
		a.Version = "dev"
	}

	if len(args) == 0 {
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return writeError(a.Stderr, EffectiveHumanFlag(rest), &qedu.ValidationError{Message: fmt.Sprintf("unexpected argument %q for %s", rest[0], cmd)})
		}
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	case "help":
		return a.runHelp(rest)
	case "version", "--version":
		return a.runVersion(rest)
	case "search":
		return a.runSearch(ctx, rest)
	case "detail":
		return a.runDetail(ctx, rest)
	case "insertion":
		return a.runInsertion(ctx, rest)
	case "compare":
		return a.runCompare(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	default:
		return writeError(a.Stderr, EffectiveHumanFlag(args), &qedu.ValidationError{Message: fmt.Sprintf("unknown command %q (run 'qedu help' for usage)", cmd)})
	}
}

func (a *App) runHelp(args []string) int {
	if len(args) == 0 {
		if err := writeUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, err)
		}
		return ExitOK
	}
	if len(args) > 1 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &qedu.ValidationError{Message: "help accepts at most one command name"})
	}
	if strings.HasPrefix(args[0], "-") {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &qedu.ValidationError{Message: fmt.Sprintf("unknown flag %q for help", args[0])})
	}
	text, ok := commandHelpText(args[0])
	if !ok {
		return writeError(a.Stderr, false, &qedu.ValidationError{Message: fmt.Sprintf("unknown help topic %q", args[0])})
	}
	if _, err := io.WriteString(a.Stdout, text); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVersion(args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("version")
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, nil)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: fmt.Sprintf("unexpected argument %q", pos[0])})
	}
	if human {
		if _, err := fmt.Fprintf(a.Stdout, "qedu-cli %s\n", sanitizeText(a.Version)); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, map[string]string{"name": "qedu-cli", "version": a.Version}); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return writeError(a.Stderr, EffectiveHumanFlag(args), &qedu.ValidationError{Message: fmt.Sprintf("mcp does not accept arguments (got %q)", args[0])})
	}
	if a.RunMCP == nil {
		return writeError(a.Stderr, false, fmt.Errorf("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runSearch(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("search")
	var (
		nivel       string
		ccaa        string
		provincia   string
		universidad string
		tipo        string
		maxNotaStr  string
		sortBy      string
		limitStr    string
		offsetStr   string
		human       bool
		timeout     time.Duration
	)
	fs.StringVar(&nivel, "nivel", "GRADO", "degree level: GRADO, MASTER, or ALL (= GRADO + MASTER)")
	fs.StringVar(&ccaa, "ccaa", "", "filter by autonomous community (accent-insensitive)")
	fs.StringVar(&provincia, "provincia", "", "filter by province (accent-insensitive)")
	fs.StringVar(&universidad, "universidad", "", "filter by university name (accent-insensitive)")
	fs.StringVar(&tipo, "tipo", "", "filter by university ownership: publica or privada")
	fs.StringVar(&maxNotaStr, "max-nota", "", "filter by maximum cutoff grade (0..14)")
	fs.StringVar(&sortBy, "sort", "nota", "sort order: nota, titulo, or universidad")
	fs.StringVar(&limitStr, "limit", strconv.Itoa(defaultSearchLimit), "maximum results to return (0 = all matching rows after offset; positive max 5000)")
	fs.StringVar(&offsetStr, "offset", "0", "number of matching results to skip (client-side, base 10)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--nivel": true, "-nivel": true,
		"--ccaa": true, "-ccaa": true,
		"--provincia": true, "-provincia": true,
		"--universidad": true, "-universidad": true,
		"--tipo": true, "-tipo": true,
		"--max-nota": true, "-max-nota": true,
		"--sort": true, "-sort": true,
		"--limit": true, "-limit": true,
		"--offset": true, "-offset": true,
		"--timeout": true, "-timeout": true,
	}

	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) == 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "search requires a <query> argument"})
	}
	if len(pos) > 1 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "search accepts a single <query> argument (quote multi-word queries)"})
	}

	limit, err := parseStrictBase10Int(limitStr, "limit")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	offset, err := parseStrictBase10Int(offsetStr, "offset")
	if err != nil {
		return writeError(a.Stderr, human, err)
	}

	var maxNota *float64
	var maxNotaExact *big.Rat
	if maxNotaStr != "" {
		if qedu.HasInvalidInputText(maxNotaStr) {
			return writeError(a.Stderr, human, &qedu.ValidationError{Message: "invalid max-nota: must be valid UTF-8 without control characters"})
		}
		rat, v, err := qedu.ParseBoundedCutoff([]byte(strings.TrimSpace(maxNotaStr)))
		if err != nil {
			return writeError(a.Stderr, human, &qedu.ValidationError{Message: fmt.Sprintf("invalid max-nota %q: %s", maxNotaStr, err.Error())})
		}
		maxNota = &v
		maxNotaExact = rat
	}

	opts := qedu.SearchOptions{
		Nivel:        nivel,
		CCAA:         ccaa,
		Provincia:    provincia,
		Universidad:  universidad,
		Tipo:         tipo,
		MaxNota:      maxNota,
		MaxNotaExact: maxNotaExact,
		Sort:         sortBy,
		Limit:        limit,
		Offset:       offset,
	}
	if err := qedu.ValidateSearchOptions(pos[0], opts); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.Search(reqCtx, pos[0], opts)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderSearchHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runDetail(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("detail")
	var (
		codTit    string
		codCentro string
		codUniv   string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&codTit, "tit", "", "degree code (codTit)")
	fs.StringVar(&codCentro, "centro", "", "center code (codCentro)")
	fs.StringVar(&codUniv, "univ", "", "university code (codUniv)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--tit": true, "-tit": true,
		"--centro": true, "-centro": true,
		"--univ": true, "-univ": true,
		"--timeout": true, "-timeout": true,
	}

	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: fmt.Sprintf("detail does not accept positional arguments (got %q)", pos[0])})
	}
	if codTit == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--tit is required"})
	}
	if codCentro == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--centro is required"})
	}
	if codUniv == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--univ is required"})
	}
	if err := qedu.ValidateDegreeIDs(codTit, codCentro, codUniv); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	detail, err := a.Client.Detail(reqCtx, codTit, codCentro, codUniv)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderDetailHuman(a.Stdout, detail); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, detail); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runInsertion(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("insertion")
	var (
		codTit    string
		codCentro string
		codUniv   string
		nivel     string
		ambito    string
		human     bool
		timeout   time.Duration
	)
	fs.StringVar(&codTit, "tit", "", "degree code (codTit)")
	fs.StringVar(&codCentro, "centro", "", "center code (codCentro)")
	fs.StringVar(&codUniv, "univ", "", "university code (codUniv)")
	fs.StringVar(&nivel, "nivel", "", "optional degree level assertion: GRADO or MASTER (resolved via detail when omitted)")
	fs.StringVar(&ambito, "ambito", "", "optional field-of-study code assertion (resolved via detail when omitted)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--tit": true, "-tit": true,
		"--centro": true, "-centro": true,
		"--univ": true, "-univ": true,
		"--nivel": true, "-nivel": true,
		"--ambito": true, "-ambito": true,
		"--timeout": true, "-timeout": true,
	}

	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: fmt.Sprintf("insertion does not accept positional arguments (got %q)", pos[0])})
	}
	if codTit == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--tit is required"})
	}
	if codCentro == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--centro is required"})
	}
	if codUniv == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--univ is required"})
	}
	if err := qedu.ValidateInsertionOptions(codTit, codCentro, codUniv, nivel, ambito); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ins, err := a.Client.Insertion(reqCtx, codTit, codCentro, codUniv, nivel, ambito)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderInsertionHuman(a.Stdout, ins); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, ins); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runCompare(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("compare")
	var (
		ambito  string
		nivel   string
		human   bool
		timeout time.Duration
	)
	fs.StringVar(&ambito, "ambito", "", "field-of-study code (e.g. 721 for Medicina)")
	fs.StringVar(&nivel, "nivel", "G", "degree level: G (Grado) or M (Master)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")

	boolFlags := map[string]bool{"--human": true, "-human": true}
	valFlags := map[string]bool{
		"--ambito": true, "-ambito": true,
		"--nivel": true, "-nivel": true,
		"--timeout": true, "-timeout": true,
	}

	pos, err := parseFlags(fs, args, boolFlags, valFlags)
	if err != nil {
		return writeError(a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: fmt.Sprintf("compare does not accept positional arguments (got %q)", pos[0])})
	}
	if ambito == "" {
		return writeError(a.Stderr, human, &qedu.ValidationError{Message: "--ambito is required"})
	}
	if err := qedu.ValidateCompareField(ambito, nivel); err != nil {
		return writeError(a.Stderr, human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmp, err := a.Client.CompareField(reqCtx, ambito, nivel)
	if err != nil {
		return writeError(a.Stderr, human, err)
	}
	if human {
		if err := renderCompareHuman(a.Stdout, cmp); err != nil {
			return writeError(a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, cmp); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseStrictBase10Int parses a strict base-10 integer (rejecting octal 010/08, hex 0x10,
// binary 0b11, underscores 1_0, plus prefixes, and whitespace/control characters).
func parseStrictBase10Int(raw, flagName string) (int, error) {
	if qedu.HasInvalidInputText(raw) {
		return 0, &qedu.ValidationError{Message: fmt.Sprintf("invalid --%s: contains invalid UTF-8 or control characters", flagName)}
	}
	s := raw
	if s == "" {
		return 0, &qedu.ValidationError{Message: fmt.Sprintf("--%s must not be empty", flagName)}
	}
	start := 0
	if s[0] == '-' {
		start = 1
		if len(s) == 1 {
			return 0, &qedu.ValidationError{Message: fmt.Sprintf("invalid --%s %q: expected base-10 integer", flagName, raw)}
		}
	}
	digits := s[start:]
	if len(digits) > 1 && digits[0] == '0' {
		return 0, &qedu.ValidationError{Message: fmt.Sprintf("invalid --%s %q: leading zeros are not allowed (base-10 integer expected)", flagName, raw)}
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, &qedu.ValidationError{Message: fmt.Sprintf("invalid --%s %q: expected base-10 integer", flagName, raw)}
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, &qedu.ValidationError{Message: fmt.Sprintf("invalid --%s %q: integer out of range", flagName, raw)}
	}
	return v, nil
}

// EffectiveHumanFlag mirrors Go's flag bool parsing (strconv.ParseBool, respecting "--")
// so parse-error and early-env-error formatting match success formatting identically.
func EffectiveHumanFlag(args []string) bool {
	human := false
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if tok == "--human" || tok == "-human" {
			human = true
			continue
		}
		if strings.HasPrefix(tok, "--human=") || strings.HasPrefix(tok, "-human=") {
			idx := strings.IndexByte(tok, '=')
			if v, err := strconv.ParseBool(tok[idx+1:]); err == nil {
				human = v
			}
		}
	}
	return human
}

func canonicalFlagName(tok string) string {
	return "--" + strings.TrimLeft(tok, "-")
}

// parseFlags allows flags and positional arguments in any order, strictly enforces "--",
// rejects empty/whitespace values on EVERY value-flag occurrence (even if later overridden),
// rejects invalid UTF-8 tokens, and rejects option-looking tokens after value-taking flags.
func parseFlags(fs *flag.FlagSet, args []string, boolFlags, valFlags map[string]bool) ([]string, error) {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			posArgs = append(posArgs, tok)
			continue
		}
		if tok == "-h" || tok == "--help" {
			return nil, &qedu.ValidationError{Message: fmt.Sprintf("run 'qedu help %s' for command usage", fs.Name())}
		}
		if eq := strings.IndexByte(tok, '='); eq >= 0 {
			name := tok[:eq]
			val := tok[eq+1:]
			if valFlags[name] {
				if !utf8.ValidString(val) {
					return nil, &qedu.ValidationError{Message: fmt.Sprintf("%s contains invalid UTF-8", canonicalFlagName(name))}
				}
				if strings.TrimSpace(val) == "" {
					return nil, &qedu.ValidationError{Message: fmt.Sprintf("%s must not be empty", canonicalFlagName(name))}
				}
				flagArgs = append(flagArgs, tok)
				continue
			}
			if boolFlags[name] {
				flagArgs = append(flagArgs, tok)
				continue
			}
			return nil, &qedu.ValidationError{Message: fmt.Sprintf("unknown flag %q", name)}
		}
		if boolFlags[tok] {
			flagArgs = append(flagArgs, tok)
			continue
		}
		if valFlags[tok] {
			if i+1 >= len(args) {
				return nil, &qedu.ValidationError{Message: fmt.Sprintf("flag %s requires a value", tok)}
			}
			next := args[i+1]
			if next == "--" || (strings.HasPrefix(next, "-") && next != "-") {
				return nil, &qedu.ValidationError{Message: fmt.Sprintf("flag %s requires a value (got option %q; pass %s=%s for a literal leading dash)", tok, next, tok, next)}
			}
			if !utf8.ValidString(next) {
				return nil, &qedu.ValidationError{Message: fmt.Sprintf("%s contains invalid UTF-8", canonicalFlagName(tok))}
			}
			if strings.TrimSpace(next) == "" {
				return nil, &qedu.ValidationError{Message: fmt.Sprintf("%s must not be empty", canonicalFlagName(tok))}
			}
			flagArgs = append(flagArgs, tok, next)
			i++
			continue
		}
		return nil, &qedu.ValidationError{Message: fmt.Sprintf("unknown flag %q", tok)}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, &qedu.ValidationError{Message: err.Error()}
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

func writeUsage(w io.Writer) error {
	const usage = `qedu — Spain QEDU (Qué Estudiar y Dónde en la Universidad) CLI & read-only stdio MCP server

Usage:
  qedu <command> [arguments] [flags]

Commands:
  search <query>                  Search Spanish university degrees & masters (client-side filtering/sorting/pagination)
  detail                          Fetch full degree details (places, ECTS, price/credit, cutoff grades, field code)
  insertion                       Fetch graduate Social Security labor insertion & mean contribution base (verified via detail)
  compare                         Compare field-of-study labor insertion by sex (Grado or Master)
  mcp                             Run read-only JSON-RPC 2.0 MCP server over stdio
  version                         Print CLI version
  help [command]                  Show general or per-command help (plain text)

Common flags:
  --human                         Terminal-safe human output (default: JSON for data commands and version; help is text, mcp is JSON-RPC stdio)
  --timeout <duration>            Request timeout (default: 25s)

Exit codes:
  0  Success
  1  Upstream, network, rate-limit (403/429), malformed response, or stdout write error
  2  Invalid arguments, flags, numeric bounds, contradictory insertion metadata, or invalid QEDU_BASE_URL
  3  Degree, labor insertion, or field comparison data not found
`
	_, err := io.WriteString(w, usage)
	return err
}

func commandHelpText(cmd string) (string, bool) {
	switch cmd {
	case "search":
		return "Usage: qedu search <query> [--nivel GRADO|MASTER|ALL] [--ccaa <name>] [--provincia <name>]\n" +
			"       [--universidad <name>] [--tipo publica|privada] [--max-nota <0..14>]\n" +
			"       [--sort nota|titulo|universidad] [--limit 20] [--offset 0] [--human] [--timeout 25s]\n" +
			"Note: Upstream QEDU ignores offset and returns all matches; filtering, sorting, offset, and limit run client-side.\n" +
			"ALL queries GRADO + MASTER (double degrees, double masters, and doctorates are separate portal levels).\n" +
			"--limit 0 returns all matching rows after offset (positive maximum is 5000); --limit and --offset require base-10 integers.\n" +
			"When --max-nota is set, entries without a numeric cutoff grade (N/A) are excluded.\n", true
	case "detail":
		return "Usage: qedu detail --tit <codTit> --centro <codCentro> --univ <codUniv> [--human] [--timeout 25s]\n" +
			"Fetch full degree card from QEDU (places, ECTS credits, price per credit, current/previous cutoff grades, field code).\n", true
	case "insertion":
		return "Usage: qedu insertion --tit <codTit> --centro <codCentro> --univ <codUniv> [--nivel GRADO|MASTER] [--ambito <cod>] [--human] [--timeout 25s]\n" +
			"Verifies the degree tuple via QEDU detail (resolving level and field_code automatically when omitted, or rejecting mismatches with exit 2),\n" +
			"then fetches Social Security indicators 4 years after graduation (affiliation rate, self-employed %, permanent contracts %,\n" +
			"university contribution group %, and annual mean contribution base — base media de cotización, NOT average salary).\n", true
	case "compare":
		return "Usage: qedu compare --ambito <codAmbito> [--nivel G|M] [--human] [--timeout 25s]\n" +
			"Compare labor insertion indicators 4 years after graduation by sex (Hombre / Mujer / Ambos sexos) for a QEDU field of study.\n", true
	case "mcp":
		return "Usage: qedu mcp\nRun the strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout.\n", true
	case "version":
		return "Usage: qedu version [--human]\nPrint the CLI version (JSON by default, plain text with --human).\n", true
	case "help":
		return "Usage: qedu help [command]\nShow general usage or detailed help for one command (search, detail, insertion, compare, mcp, version, help).\n", true
	default:
		return "", false
	}
}
