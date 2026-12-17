package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AbrahamCete/qedu-cli/internal/qedu"
)

type errWriter struct {
	err error
}

func (w errWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func newTestServer(t *testing.T, hitCounter *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hitCounter != nil {
			hitCounter.Add(1)
		}
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		switch vals.Get("action") {
		case "tarjeta":
			if vals.Get("consulta") == "rate_limit" {
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if vals.Get("consulta") == "ansi_test" {
				_, _ = w.Write([]byte(`[{
					"codTitula":"1",
					"ccaa":"Andalucía",
					"titulacion":"Grado \u001b[31mMalicioso\u001b[0m \u202eRTO",
					"tipoUniversidad":"Pública",
					"nombreCentro":"Centro",
					"tipoCentro":"Propio",
					"nombreUniversidad":"Universidad \u009bTest",
					"notaCorte":"12.50",
					"nivel":"GRADO",
					"codCentro":"2",
					"codUniv":"3",
					"anio":"2025-2026",
					"provincia":"Sevilla",
					"modalidad":"1",
					"idiomaextranjero":"0"
				}]`))
				return
			}
			_, _ = w.Write([]byte(`[{
				"codTitula":"2501362",
				"ccaa":"Andalucía",
				"titulacion":"Grado en Medicina",
				"tipoUniversidad":"Pública",
				"nombreCentro":"Facultad de Medicina",
				"tipoCentro":"Propio",
				"nombreUniversidad":"Universidad de Sevilla",
				"notaCorte":"13.34",
				"nivel":"GRADO",
				"codCentro":"41008362",
				"codUniv":"017",
				"anio":"2025-2026",
				"provincia":"Sevilla",
				"modalidad":"1",
				"idiomaextranjero":"0"
			}]`))
		case "detalle":
			if vals.Get("codTit") == "missing" {
				_, _ = w.Write([]byte(`""`))
				return
			}
			if vals.Get("codTit") == "4316101" {
				_, _ = w.Write([]byte(`{
					"titulacion":"Máster Universitario en Investigación en Medicina Traslacional",
					"nombreCentro":"Facultad de Medicina",
					"tipoCentro":"Propio",
					"modalidad":"Presencial",
					"idiomaextranjero":"No",
					"plazas":"60",
					"tasas":"81,3",
					"enlace":"https://www.ucm.es/estudios/master",
					"tipoUniversidad":"Pública",
					"nombreUniversidad":"Universidad Complutense de Madrid",
					"ccaa":"Madrid (Comunidad de)",
					"provincia":"Madrid",
					"creditos":"60",
					"precio":"45,02 €",
					"notaCorte":"N/D",
					"notaCorteAnt":"N/D",
					"notaAdmision":"N/D",
					"ambito":"729",
					"nivel":"MASTER",
					"anioActual":"2025-2026",
					"anioAnterior":"2024-2025"
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"titulacion":"Grado en Medicina",
				"nombreCentro":"Facultad de Medicina",
				"tipoCentro":"Propio",
				"modalidad":"Presencial",
				"idiomaextranjero":"No",
				"plazas":"352",
				"tasas":"94,92",
				"enlace":"https://www.us.es/estudiar",
				"tipoUniversidad":"Pública",
				"nombreUniversidad":"Universidad de Sevilla",
				"ccaa":"Andalucía",
				"provincia":"Sevilla",
				"creditos":"360",
				"precio":"12,62 €",
				"notaCorte":"13,34",
				"notaCorteAnt":"13,45",
				"notaAdmision":"N/D",
				"ambito":"721",
				"nivel":"GRADO",
				"anioActual":"2025-2026",
				"anioAnterior":"2024-2025"
			}`))
		case "detalleIn":
			if vals.Get("codTit") == "missing" {
				_, _ = w.Write([]byte(`""`))
				return
			}
			if vals.Get("codTit") == "4316101" {
				_, _ = w.Write([]byte(`{
					"tasaAfiliacion":"81,3%",
					"porcentajeAutonomos":"0%",
					"porcentajeIndefinidos":"NC",
					"porcentajeCotizacion":"88,89%",
					"baseMedia":"29 615,86 €"
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"tasaAfiliacion":"94,92%",
				"porcentajeAutonomos":"0%",
				"porcentajeIndefinidos":"2,35%",
				"porcentajeCotizacion":"100%",
				"baseMedia":"41 826,33 €"
			}`))
		case "detalleAmb":
			if vals.Get("ambito") == "999" {
				_, _ = w.Write([]byte(`""`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"tasaAfiliacion":"93,47","porcentajeAutonomos":"0,95","porcentajeCotizacion":"99,45","baseMedia":"44 526,31","sexo":"Hombre","ambito":"Medicina"},
				{"tasaAfiliacion":"94,03","porcentajeAutonomos":"0,81","porcentajeCotizacion":"99,79","baseMedia":"43 974,77","sexo":"Mujer","ambito":"Medicina"}
			]`))
		}
	}))
}

func TestEffectiveHumanFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "none", args: []string{"search", "medicina"}, want: false},
		{name: "bare --human", args: []string{"search", "medicina", "--human"}, want: true},
		{name: "single dash -human", args: []string{"-human"}, want: true},
		{name: "explicit false overrides true", args: []string{"--human", "--human=false"}, want: false},
		{name: "explicit 1", args: []string{"--human=1"}, want: true},
		{name: "after double dash ignored", args: []string{"search", "--", "--human"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffectiveHumanFlag(tt.args); got != tt.want {
				t.Fatalf("EffectiveHumanFlag(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestAppCommandsAndExitCodes(t *testing.T) {
	var hits atomic.Int32
	srv := newTestServer(t, &hits)
	defer srv.Close()

	client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
		wantZeroIO bool
	}{
		{
			name:       "no args shows usage",
			args:       nil,
			wantCode:   ExitOK,
			wantStdout: "qedu — Spain QEDU",
		},
		{
			name:       "version json",
			args:       []string{"version"},
			wantCode:   ExitOK,
			wantStdout: `"version": "1.2.3"`,
		},
		{
			name:       "version human",
			args:       []string{"version", "--human"},
			wantCode:   ExitOK,
			wantStdout: "qedu-cli 1.2.3",
		},
		{
			name:       "help search",
			args:       []string{"help", "search"},
			wantCode:   ExitOK,
			wantStdout: "Usage: qedu search",
		},
		{
			name:       "L10 help help exits 0",
			args:       []string{"help", "help"},
			wantCode:   ExitOK,
			wantStdout: "Usage: qedu help",
		},
		{
			name:       "help unknown topic",
			args:       []string{"help", "bogus"},
			wantCode:   ExitUsage,
			wantStderr: `"code": "invalid_arguments"`,
		},
		{
			name:       "help rejects flag",
			args:       []string{"help", "--human"},
			wantCode:   ExitUsage,
			wantStderr: "unknown flag",
		},
		{
			name:       "unknown command",
			args:       []string{"nonexistent"},
			wantCode:   ExitUsage,
			wantStderr: "unknown command",
		},
		{
			name:       "search json with interleaved flags",
			args:       []string{"search", "--nivel", "GRADO", "medicina", "--limit", "5"},
			wantCode:   ExitOK,
			wantStdout: `"cod_tit": "2501362"`,
		},
		{
			name:       "search human",
			args:       []string{"search", "medicina", "--human"},
			wantCode:   ExitOK,
			wantStdout: "Universidad de Sevilla",
		},
		{
			name:       "search rejects empty flag value",
			args:       []string{"search", "medicina", "--ccaa="},
			wantCode:   ExitUsage,
			wantStderr: "--ccaa must not be empty",
			wantZeroIO: true,
		},
		{
			name:       "L01 earlier empty inline flag not erased by later flag",
			args:       []string{"search", "medicina", "--ccaa=", "--ccaa=Andalucia"},
			wantCode:   ExitUsage,
			wantStderr: "--ccaa must not be empty",
			wantZeroIO: true,
		},
		{
			name:       "L01 earlier empty separate flag not erased by later flag",
			args:       []string{"search", "medicina", "--ccaa", "   ", "--ccaa", "Andalucia"},
			wantCode:   ExitUsage,
			wantStderr: "--ccaa must not be empty",
			wantZeroIO: true,
		},
		{
			name:       "L01 earlier empty --max-nota not erased by later flag",
			args:       []string{"search", "medicina", "--max-nota=", "--max-nota=14"},
			wantCode:   ExitUsage,
			wantStderr: "--max-nota must not be empty",
			wantZeroIO: true,
		},
		{
			name:       "L01 earlier empty --tit not erased by later flag",
			args:       []string{"detail", "--tit=", "--tit", "2501362", "--centro", "41008362", "--univ", "017"},
			wantCode:   ExitUsage,
			wantStderr: "--tit must not be empty",
			wantZeroIO: true,
		},
		{
			name:       "L02 octal --limit=010 rejected",
			args:       []string{"search", "medicina", "--limit=010"},
			wantCode:   ExitUsage,
			wantStderr: "leading zeros",
			wantZeroIO: true,
		},
		{
			name:       "L02 hex --limit=0x10 rejected",
			args:       []string{"search", "medicina", "--limit=0x10"},
			wantCode:   ExitUsage,
			wantStderr: "base-10 integer",
			wantZeroIO: true,
		},
		{
			name:       "L02 binary --limit=0b11 rejected",
			args:       []string{"search", "medicina", "--limit=0b11"},
			wantCode:   ExitUsage,
			wantStderr: "base-10 integer",
			wantZeroIO: true,
		},
		{
			name:       "L02 underscore --limit=1_0 rejected",
			args:       []string{"search", "medicina", "--limit=1_0"},
			wantCode:   ExitUsage,
			wantStderr: "base-10 integer",
			wantZeroIO: true,
		},
		{
			name:       "L02 octal --offset=010 rejected",
			args:       []string{"search", "medicina", "--offset=010"},
			wantCode:   ExitUsage,
			wantStderr: "leading zeros",
			wantZeroIO: true,
		},
		{
			name:       "L03 punctuated --tipo=--publica rejected",
			args:       []string{"search", "medicina", "--tipo=--publica"},
			wantCode:   ExitUsage,
			wantStderr: "invalid tipo",
			wantZeroIO: true,
		},
		{
			name:       "L03 punctuated --tipo=privada! rejected",
			args:       []string{"search", "medicina", "--tipo=privada!"},
			wantCode:   ExitUsage,
			wantStderr: "invalid tipo",
			wantZeroIO: true,
		},
		{
			name:       "M06 max-nota 14.0000000000000001 rejected before IO",
			args:       []string{"search", "medicina", "--max-nota=14.0000000000000001"},
			wantCode:   ExitUsage,
			wantStderr: "invalid max-nota",
			wantZeroIO: true,
		},
		{
			name:       "M06 max-nota -1e-9999 rejected before IO",
			args:       []string{"search", "medicina", "--max-nota=-1e-9999"},
			wantCode:   ExitUsage,
			wantStderr: "invalid max-nota",
			wantZeroIO: true,
		},
		{
			name:       "M06 max-nota 1e-9999 rejected before IO",
			args:       []string{"search", "medicina", "--max-nota=1e-9999"},
			wantCode:   ExitUsage,
			wantStderr: "invalid max-nota",
			wantZeroIO: true,
		},
		{
			name:       "M06 exact max-nota 13.339999999999999999999 excludes 13.34",
			args:       []string{"search", "medicina", "--max-nota=13.339999999999999999999"},
			wantCode:   ExitOK,
			wantStdout: `"total_matching": 0`,
		},
		{
			name:       "M07 raw invalid UTF-8 query rejected before IO",
			args:       []string{"search", "med\xfficina"},
			wantCode:   ExitUsage,
			wantStderr: "valid UTF-8",
			wantZeroIO: true,
		},
		{
			name:       "M07 C1 CSI query rejected before IO",
			args:       []string{"search", "a\u009bb"},
			wantCode:   ExitUsage,
			wantStderr: "control characters",
			wantZeroIO: true,
		},
		{
			name:       "search rejects option-looking value",
			args:       []string{"search", "medicina", "--ccaa", "--human"},
			wantCode:   ExitUsage,
			wantStderr: "requires a value",
			wantZeroIO: true,
		},
		{
			name:       "search rejects invalid max-nota",
			args:       []string{"search", "medicina", "--max-nota", "20"},
			wantCode:   ExitUsage,
			wantStderr: "invalid max-nota",
			wantZeroIO: true,
		},
		{
			name:       "search rejects non-positive timeout",
			args:       []string{"search", "medicina", "--timeout", "0s"},
			wantCode:   ExitUsage,
			wantStderr: "--timeout must be greater than 0",
			wantZeroIO: true,
		},
		{
			name:       "search rate limit returns exit 1",
			args:       []string{"search", "rate_limit"},
			wantCode:   ExitUpstream,
			wantStderr: `"code": "rate_limited"`,
		},
		{
			name:       "detail json",
			args:       []string{"detail", "--tit", "2501362", "--centro", "41008362", "--univ", "017"},
			wantCode:   ExitOK,
			wantStdout: `"price_per_credit_eur": 12.62`,
		},
		{
			name:       "detail human",
			args:       []string{"detail", "--tit", "2501362", "--centro", "41008362", "--univ", "017", "--human"},
			wantCode:   ExitOK,
			wantStdout: "Grado en Medicina",
		},
		{
			name:       "detail missing required flag",
			args:       []string{"detail", "--tit", "2501362", "--centro", "41008362"},
			wantCode:   ExitUsage,
			wantStderr: "--univ is required",
			wantZeroIO: true,
		},
		{
			name:       "detail not found returns exit 3",
			args:       []string{"detail", "--tit", "missing", "--centro", "41008362", "--univ", "017"},
			wantCode:   ExitNotFound,
			wantStderr: `"code": "not_found"`,
		},
		{
			name:       "insertion json",
			args:       []string{"insertion", "--tit", "2501362", "--centro", "41008362", "--univ", "017", "--nivel", "GRADO", "--ambito", "721"},
			wantCode:   ExitOK,
			wantStdout: `"contribution_base_eur": 41826.33`,
		},
		{
			name:       "H01 insertion with omitted --nivel resolves MASTER and field_code 729",
			args:       []string{"insertion", "--tit", "4316101", "--centro", "28027035", "--univ", "010"},
			wantCode:   ExitOK,
			wantStdout: `"level": "MASTER"`,
		},
		{
			name:       "H01 insertion rejects contradicting --nivel MASTER on GRADO with exit 2",
			args:       []string{"insertion", "--tit", "2501362", "--centro", "41008362", "--univ", "017", "--nivel", "MASTER"},
			wantCode:   ExitUsage,
			wantStderr: "does not match degree detail level",
		},
		{
			name:       "insertion human clarifies contribution base and scope",
			args:       []string{"insertion", "--tit", "2501362", "--centro", "41008362", "--univ", "017", "--human"},
			wantCode:   ExitOK,
			wantStdout: "Mean contribution base",
		},
		{
			name:       "insertion not found returns exit 3",
			args:       []string{"insertion", "--tit", "missing", "--centro", "41008362", "--univ", "017"},
			wantCode:   ExitNotFound,
			wantStderr: `"code": "not_found"`,
		},
		{
			name:       "compare json",
			args:       []string{"compare", "--ambito", "721", "--nivel", "G"},
			wantCode:   ExitOK,
			wantStdout: `"field_name": "Medicina"`,
		},
		{
			name:       "compare human",
			args:       []string{"compare", "--ambito", "721", "--nivel", "G", "--human"},
			wantCode:   ExitOK,
			wantStdout: "Hombre",
		},
		{
			name:       "compare missing ambito returns exit 2",
			args:       []string{"compare"},
			wantCode:   ExitUsage,
			wantStderr: "--ambito is required",
			wantZeroIO: true,
		},
		{
			name:       "compare not found returns exit 3",
			args:       []string{"compare", "--ambito", "999", "--nivel", "G"},
			wantCode:   ExitNotFound,
			wantStderr: `"code": "not_found"`,
		},
		{
			name:       "mcp rejects extra args",
			args:       []string{"mcp", "--human"},
			wantCode:   ExitUsage,
			wantStderr: "mcp does not accept arguments",
			wantZeroIO: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			beforeHits := hits.Load()
			var stdout, stderr bytes.Buffer
			app := &App{
				Version: "1.2.3",
				Client:  client,
				Stdin:   strings.NewReader(""),
				Stdout:  &stdout,
				Stderr:  &stderr,
			}
			code := app.Run(context.Background(), tt.args)
			if code != tt.wantCode {
				t.Fatalf("code=%d, want %d (stdout=%q stderr=%q)", code, tt.wantCode, stdout.String(), stderr.String())
			}
			if tt.wantZeroIO && hits.Load() != beforeHits {
				t.Fatalf("expected 0 HTTP hits, got %d", hits.Load()-beforeHits)
			}
			if tt.wantStdout != "" && !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Fatalf("stdout %q missing %q", stdout.String(), tt.wantStdout)
			}
			if tt.wantStderr != "" && !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Fatalf("stderr %q missing %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}

func TestHumanSanitizationAndJSONDisplayControlEscaping(t *testing.T) {
	srv := newTestServer(t, nil)
	defer srv.Close()

	client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

	// Human output strips ANSI/BiDi/C1 controls
	var stdout, stderr bytes.Buffer
	app := &App{Version: "1.0.0", Client: client, Stdout: &stdout, Stderr: &stderr}
	code := app.Run(context.Background(), []string{"search", "ansi_test", "--human"})
	if code != ExitOK {
		t.Fatalf("unexpected code=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\u202e") || strings.Contains(out, "\u009b") {
		t.Fatalf("human output contained unsanitized ANSI/BiDi/C1 controls: %q", out)
	}
	if !strings.Contains(out, "Grado Malicioso RTO") {
		t.Fatalf("expected sanitized text preserved, got %q", out)
	}

	// M07: JSON stdout ALSO escapes C1/BiDi display controls while preserving decoded JSON values
	stdout.Reset()
	stderr.Reset()
	code = app.Run(context.Background(), []string{"search", "ansi_test"})
	if code != ExitOK {
		t.Fatalf("unexpected code=%d stderr=%q", code, stderr.String())
	}
	rawJSONOut := stdout.String()
	if strings.Contains(rawJSONOut, "\u202e") || strings.Contains(rawJSONOut, "\u009b") {
		t.Fatalf("JSON stdout leaked raw BiDi/C1 control: %q", rawJSONOut)
	}
	if !strings.Contains(rawJSONOut, `\u202e`) || !strings.Contains(rawJSONOut, `\u009b`) {
		t.Fatalf("JSON stdout did not escape BiDi/C1 controls: %q", rawJSONOut)
	}
	var parsedSearch qedu.SearchResult
	if err := json.Unmarshal(stdout.Bytes(), &parsedSearch); err != nil {
		t.Fatalf("stdout JSON invalid: %v", err)
	}
	if len(parsedSearch.Results) != 1 || !strings.Contains(parsedSearch.Results[0].Title, "\u202e") {
		t.Fatalf("decoded stdout JSON value altered: %+v", parsedSearch.Results)
	}

	// JSON stderr escaping
	var errBuf bytes.Buffer
	ec := WriteError(&errBuf, false, &qedu.ValidationError{Message: "bad \u202einput\u009b"})
	if ec != ExitUsage {
		t.Fatalf("expected ExitUsage, got %d", ec)
	}
	rawErr := errBuf.String()
	if strings.Contains(rawErr, "\u202e") || strings.Contains(rawErr, "\u009b") {
		t.Fatalf("JSON stderr leaked raw BiDi/C1 control: %q", rawErr)
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(errBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("stderr not valid JSON: %v", err)
	}
	if parsed.Error.Message != "bad \u202einput\u009b" {
		t.Fatalf("decoded JSON message altered: %q", parsed.Error.Message)
	}
}

func TestStdoutWriteErrorPropagatesExit1(t *testing.T) {
	var stderr bytes.Buffer
	app := &App{
		Version: "1.0.0",
		Stdout:  errWriter{err: errors.New("disk full")},
		Stderr:  &stderr,
	}
	code := app.Run(context.Background(), []string{"version"})
	if code != ExitUpstream {
		t.Fatalf("expected ExitUpstream (1) on stdout write failure, got %d (stderr=%q)", code, stderr.String())
	}
}
