package qedu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateLoopbackBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "localhost http", raw: "http://localhost:8080/", want: "http://localhost:8080"},
		{name: "localhost uppercase ASCII canonicalized", raw: "HTTP://LOCALHOST:18080", want: "http://localhost:18080"},
		{name: "localhost mixed case canonicalized", raw: "http://LocAlHost:18080/", want: "http://localhost:18080"},
		{name: "ipv4 loopback", raw: "http://127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{name: "ipv6 loopback bracketed", raw: "https://[::1]:8443/", want: "https://[::1]:8443"},
		{name: "empty", raw: "   ", wantErr: true},
		{name: "control char rejected", raw: "http://localhost:8080\u009b", wantErr: true},
		{name: "remote host rejected", raw: "https://www.ciencia.gob.es", wantErr: true},
		{name: "unicode lookalike rejected", raw: "http://localho\u017ft:8080", wantErr: true},
		{name: "userinfo rejected", raw: "http://user:pass@127.0.0.1:8080", wantErr: true},
		{name: "query rejected", raw: "http://127.0.0.1:8080?a=1", wantErr: true},
		{name: "force query rejected", raw: "http://127.0.0.1:8080?", wantErr: true},
		{name: "fragment rejected", raw: "http://127.0.0.1:8080#frag", wantErr: true},
		{name: "empty fragment rejected", raw: "http://127.0.0.1:8080#", wantErr: true},
		{name: "empty port rejected", raw: "http://127.0.0.1:", wantErr: true},
		{name: "unbracketed ipv6 rejected", raw: "http://::1:8080", wantErr: true},
		{name: "ftp scheme rejected", raw: "ftp://127.0.0.1:21", wantErr: true},
		{name: "port out of range rejected", raw: "http://127.0.0.1:70000", wantErr: true},
		{name: "ipv6 zone id rejected", raw: "http://[::1%25lo0]:8080", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateLoopbackBaseURL(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.raw, got)
				}
				var valErr *ValidationError
				if !errors.As(err, &valErr) {
					t.Fatalf("expected ValidationError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoopbackBypassesEnvironmentProxyOnMixedCaseAndRedirects(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	var originHits atomic.Int32
	var originSrv *httptest.Server
	originSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit := originHits.Add(1)
		if r.URL.Path == qeduEndpointPath && hit == 1 {
			// Redirect to uppercase hostname on same origin/port (case-only 307 redirect).
			u, _ := url.Parse(originSrv.URL)
			redirHost := strings.ToUpper(r.Host)
			if redirHost == "" {
				redirHost = fmt.Sprintf("LOCALHOST:%s", u.Port())
			}
			http.Redirect(w, r, fmt.Sprintf("http://%s/redirected", redirHost), http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer originSrv.Close()

	u, err := url.Parse(originSrv.URL)
	if err != nil {
		t.Fatalf("parse origin URL: %v", err)
	}

	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("NO_PROXY", "")

	for _, hostVariant := range []string{"LOCALHOST", "LocAlHost", "localhost", "127.0.0.1"} {
		t.Run("host_"+hostVariant, func(t *testing.T) {
			originHits.Store(0)
			proxyHits.Store(0)

			rawURL := fmt.Sprintf("http://%s:%s", hostVariant, u.Port())
			validated, err := ValidateLoopbackBaseURL(rawURL)
			if err != nil {
				t.Fatalf("ValidateLoopbackBaseURL(%q) failed: %v", rawURL, err)
			}
			c := NewClient(WithBaseURL(validated), WithRetryDelay(0))
			res, err := c.Search(context.Background(), "medicina", SearchOptions{})
			if err != nil {
				t.Fatalf("Search via %s failed: %v", hostVariant, err)
			}
			if res.Count != 0 {
				t.Fatalf("expected 0 results, got %d", res.Count)
			}
			if proxyHits.Load() != 0 {
				t.Fatalf("proxy received %d hits for loopback host %s (expected 0)", proxyHits.Load(), hostVariant)
			}
			if originHits.Load() < 1 {
				t.Fatalf("origin server received 0 hits for %s", hostVariant)
			}
		})
	}
}

func TestParseSpanishFloat(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		wantOK bool
		want   float64
	}{
		{name: "dot decimal", raw: "13.34", wantOK: true, want: 13.34},
		{name: "comma decimal", raw: "13,34", wantOK: true, want: 13.34},
		{name: "euro price", raw: "12,62 €", wantOK: true, want: 12.62},
		{name: "spaced thousands euro", raw: "41 826,33 €", wantOK: true, want: 41826.33},
		{name: "nbsp thousands euro", raw: "41\u00a0826,33\u00a0€", wantOK: true, want: 41826.33},
		{name: "dot thousands comma decimal", raw: "41.826,33 €", wantOK: true, want: 41826.33},
		{name: "percentage", raw: "94,92%", wantOK: true, want: 94.92},
		{name: "exact zero percentage", raw: "0%", wantOK: true, want: 0},
		{name: "integer percentage", raw: "100%", wantOK: true, want: 100},
		{name: "missing N/D", raw: "N/D", wantOK: false},
		{name: "missing N/A", raw: "N/A", wantOK: false},
		{name: "missing NC", raw: "NC", wantOK: false},
		{name: "missing dash", raw: "-", wantOK: false},
		{name: "missing empty", raw: "   ", wantOK: false},
		{name: "missing null", raw: "null", wantOK: false},
		{name: "invalid NaN", raw: "NaN", wantOK: false},
		{name: "invalid text", raw: "abc", wantOK: false},
		// M05 hardened malformed numeric strings
		{name: "malformed comma then dot", raw: "1,2.3", wantOK: false},
		{name: "malformed dot groups", raw: "1.2.3,4", wantOK: false},
		{name: "malformed space groups", raw: "1 2,3", wantOK: false},
		{name: "malformed double unit percent euro", raw: "13%€", wantOK: false},
		{name: "malformed double unit euro percent", raw: "13€%", wantOK: false},
		{name: "malformed mixed dot and space thousands", raw: "1.234 567,00", wantOK: false},
		{name: "nonzero float64 underflow rejected", raw: "0," + strings.Repeat("0", 400) + "1", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseSpanishFloat(tt.raw)
			if ok != tt.wantOK {
				t.Fatalf("ParseSpanishFloat(%q) ok=%v, want %v (got=%v)", tt.raw, ok, tt.wantOK, got)
			}
			if !tt.wantOK {
				if got != nil {
					t.Fatalf("expected nil pointer for %q, got %v", tt.raw, *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("expected non-nil pointer for %q", tt.raw)
			}
			if *got != tt.want {
				t.Fatalf("ParseSpanishFloat(%q) = %v, want %v", tt.raw, *got, tt.want)
			}
		})
	}
}

func TestParseSpanishInt(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		wantOK bool
		want   int
	}{
		{name: "plain int", raw: "352", wantOK: true, want: 352},
		{name: "spaced thousands", raw: "1 250", wantOK: true, want: 1250},
		{name: "dot thousands", raw: "1.250", wantOK: true, want: 1250},
		{name: "zero", raw: "0", wantOK: true, want: 0},
		{name: "missing N/D", raw: "N/D", wantOK: false},
		{name: "decimal rejected", raw: "12,5", wantOK: false},
		{name: "bad space grouping rejected", raw: "1 25", wantOK: false},
		{name: "bad dot grouping rejected", raw: "1.2.3", wantOK: false},
		{name: "empty", raw: "", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseSpanishInt(tt.raw)
			if ok != tt.wantOK {
				t.Fatalf("ParseSpanishInt(%q) ok=%v, want %v", tt.raw, ok, tt.wantOK)
			}
			if tt.wantOK && (got == nil || *got != tt.want) {
				t.Fatalf("ParseSpanishInt(%q) = %v, want %d", tt.raw, got, tt.want)
			}
			if !tt.wantOK && got != nil {
				t.Fatalf("expected nil pointer for %q", tt.raw)
			}
		})
	}
}

func TestParseBoundedCutoffAndSurrogates(t *testing.T) {
	t.Run("exact cutoff bounds reject float64 rounding bypasses", func(t *testing.T) {
		bad := []string{
			"14.0000000000000001",
			"-1e-9999",
			"1e-9999",
			"-1e-20",
			"14.1",
			"-0.01",
			"1e31",
			"NaN",
		}
		for _, tok := range bad {
			if _, _, err := ParseBoundedCutoff([]byte(tok)); err == nil {
				t.Fatalf("ParseBoundedCutoff(%q) expected error, got nil", tok)
			}
		}

		good := []string{"0", "0.0", "13.34", "14", "14.0", "1.334e1"}
		for _, tok := range good {
			if rat, _, err := ParseBoundedCutoff([]byte(tok)); err != nil || rat == nil {
				t.Fatalf("ParseBoundedCutoff(%q) unexpected error: %v", tok, err)
			}
		}
	})

	t.Run("unpaired UTF-16 surrogate escape detection", func(t *testing.T) {
		cases := []struct {
			name string
			json string
			want bool
		}{
			{name: "plain ASCII", json: `"medicina"`, want: false},
			{name: "valid surrogate pair", json: `"a\uD83D\uDE00b"`, want: false},
			{name: "escaped backslash before uD800", json: `"a\\uD800b"`, want: false},
			{name: "lone high surrogate", json: `"a\uD800b"`, want: true},
			{name: "lone low surrogate", json: `"a\uDC00b"`, want: true},
			{name: "double high surrogate", json: `"a\uD800\uD800b"`, want: true},
			{name: "high followed by non-surrogate", json: `"a\uD800\u0041b"`, want: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := HasUnpairedSurrogateEscape([]byte(tc.json)); got != tc.want {
					t.Fatalf("HasUnpairedSurrogateEscape(%s) = %v, want %v", tc.json, got, tc.want)
				}
			})
		}
	})
}

func TestExactEnumAndLanguageNormalization(t *testing.T) {
	t.Run("NormalizeUniversityType rejects punctuation", func(t *testing.T) {
		for _, valid := range []struct {
			in, want string
		}{
			{"publica", "publica"},
			{"Pública", "publica"},
			{"pu\u0301blica", "publica"},
			{"PRIVADA", "privada"},
			{"", ""},
		} {
			got, err := NormalizeUniversityType(valid.in)
			if err != nil || got != valid.want {
				t.Fatalf("NormalizeUniversityType(%q) = (%q, %v), want (%q, nil)", valid.in, got, err, valid.want)
			}
		}
		for _, bad := range []string{"--publica", "privada!", "publica?", "publica."} {
			if got, err := NormalizeUniversityType(bad); err == nil {
				t.Fatalf("NormalizeUniversityType(%q) expected error, got %q", bad, got)
			}
		}
	})

	t.Run("parseForeignLanguage strictly accepts 0/1/no/si", func(t *testing.T) {
		for _, tc := range []struct {
			in      string
			wantNil bool
			wantVal bool
		}{
			{in: "1", wantVal: true},
			{in: "Sí", wantVal: true},
			{in: "si\u0301", wantVal: true},
			{in: "0", wantVal: false},
			{in: "No", wantVal: false},
			{in: "-1", wantNil: true},
			{in: "-0", wantNil: true},
			{in: "0%", wantNil: true},
			{in: "yes", wantNil: true},
			{in: "true", wantNil: true},
		} {
			got := parseForeignLanguage(tc.in)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("parseForeignLanguage(%q) = %v, want nil", tc.in, *got)
				}
				continue
			}
			if got == nil || *got != tc.wantVal {
				t.Fatalf("parseForeignLanguage(%q) = %v, want %v", tc.in, got, tc.wantVal)
			}
		}
	})
}

func TestRuneLengthAndControlValidation(t *testing.T) {
	// 110 accented Spanish characters = 220 UTF-8 bytes, but 110 <= 200 runes (M08).
	q110 := strings.Repeat("é", 110)
	if err := ValidateSearchOptions(q110, SearchOptions{}); err != nil {
		t.Fatalf("110-rune accented query should pass: %v", err)
	}
	q201 := strings.Repeat("é", 201)
	if err := ValidateSearchOptions(q201, SearchOptions{}); err == nil {
		t.Fatal("201-rune query should fail")
	}

	// Invalid UTF-8 and C1 CSI controls rejected (M07).
	for _, bad := range []string{"med\xfficina", "a\u009bb", "a\u202eb", "a\x00b"} {
		if err := ValidateSearchOptions(bad, SearchOptions{}); err == nil {
			t.Fatalf("expected error for invalid query %q", bad)
		}
	}

	// Raw code tokens reject surrounding whitespace (M08).
	if err := ValidateDegreeIDs(" 2501362 ", "41008362", "017"); err == nil {
		t.Fatal("expected whitespace-padded codTit to fail")
	}
	if err := ValidateDegreeIDs("2501362", "\t41008362\n", "017"); err == nil {
		t.Fatal("expected control-padded codCentro to fail")
	}
	if err := ValidateCompareField(" 721 ", "G"); err == nil {
		t.Fatal("expected whitespace-padded ambito to fail")
	}
}

func TestSearchFilteringSortingPagination(t *testing.T) {
	const sampleSearchJSON = `[
		{
			"codTitula": "2501362",
			"ccaa": "Andalucía",
			"titulacion": "Grado en Medicina",
			"tipoUniversidad": "Pública",
			"nombreCentro": "Facultad de Medicina",
			"tipoCentro": "Propio",
			"nombreUniversidad": "Universidad de Sevilla",
			"notaCorte": "13.34",
			"nivel": "GRADO",
			"codCentro": "41008362",
			"codUniv": "017",
			"anio": "2025-2026",
			"provincia": "Sevilla",
			"modalidad": "1",
			"idiomaextranjero": "0",
			"tipoUniversidadFiltro": "1",
			"notaCorteFiltro": "13.34"
		},
		{
			"codTitula": "2509999",
			"ccaa": "Cataluña",
			"titulacion": "Grado en Medicina",
			"tipoUniversidad": "Privada",
			"nombreCentro": "Facultad de Medicina",
			"tipoCentro": "Propio",
			"nombreUniversidad": "Universidad de Vic",
			"notaCorte": "11.62",
			"nivel": "GRADO",
			"codCentro": "08000001",
			"codUniv": "099",
			"anio": "2025-2026",
			"provincia": "Barcelona",
			"modalidad": "2",
			"idiomaextranjero": "1"
		},
		{
			"codTitula": "4316101",
			"ccaa": "Madrid (Comunidad de)",
			"titulacion": "Máster Universitario en Medicina Traslacional",
			"tipoUniversidad": "Pública",
			"nombreCentro": "Facultad de Medicina",
			"tipoCentro": "Propio",
			"nombreUniversidad": "Universidad Complutense de Madrid",
			"notaCorte": "N/A",
			"nivel": "MASTER",
			"codCentro": "28027035",
			"codUniv": "010",
			"anio": "2025-2026",
			"provincia": "Madrid",
			"modalidad": "-1",
			"idiomaextranjero": "0"
		}
	]`

	var gotAction, gotConsulta, gotNiveles string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			t.Errorf("unexpected content-type %q", r.Header.Get("Content-Type"))
		}
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		gotAction = vals.Get("action")
		gotConsulta = vals.Get("consulta")
		gotNiveles = vals.Get("niveles")
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		_, _ = w.Write([]byte(sampleSearchJSON))
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

	t.Run("all levels default sort by cutoff desc with N/A last", func(t *testing.T) {
		res, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "ALL", Limit: 10})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotAction != "tarjeta" || gotConsulta != "medicina" || gotNiveles != "'GRADO','MASTER'" {
			t.Fatalf("unexpected form fields: action=%q consulta=%q niveles=%q", gotAction, gotConsulta, gotNiveles)
		}
		if res.UpstreamTotal != 3 || res.TotalMatching != 3 || res.Count != 3 {
			t.Fatalf("unexpected counts: %+v", res)
		}
		if res.Results[0].CodTit != "2501362" || res.Results[1].CodTit != "2509999" || res.Results[2].CodTit != "4316101" {
			t.Fatalf("unexpected order: %v, %v, %v", res.Results[0].CodTit, res.Results[1].CodTit, res.Results[2].CodTit)
		}
		if res.Results[0].CutoffGrade == nil || *res.Results[0].CutoffGrade != 13.34 {
			t.Fatalf("expected 13.34 cutoff grade, got %v", res.Results[0].CutoffGrade)
		}
		if res.Results[2].CutoffGrade != nil {
			t.Fatalf("expected nil cutoff grade for N/A, got %v", *res.Results[2].CutoffGrade)
		}
		if res.Results[2].CutoffGradeRaw != "N/A" {
			t.Fatalf("expected raw N/A preserved, got %q", res.Results[2].CutoffGradeRaw)
		}
		if res.Results[0].Modality != "Presencial" || res.Results[1].Modality != "Semi/No presencial" || res.Results[2].Modality != "Varias modalidades" {
			t.Fatalf("unexpected modalities: %q, %q, %q", res.Results[0].Modality, res.Results[1].Modality, res.Results[2].Modality)
		}
		if res.Results[1].ForeignLanguage == nil || !*res.Results[1].ForeignLanguage {
			t.Fatalf("expected foreign language true for code 1")
		}
	})

	t.Run("accent-insensitive CCAA NFC and NFD filter", func(t *testing.T) {
		// NFD decomposed "Andaluci\u0301a"
		res, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "ALL", CCAA: "Andaluci\u0301a", Limit: 10})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.TotalMatching != 1 || res.Results[0].CodTit != "2501362" {
			t.Fatalf("expected Sevilla match, got %+v", res.Results)
		}
	})

	t.Run("exact MaxNotaExact prevents binary64 rounding bypass on 13.34", func(t *testing.T) {
		rat, v, err := ParseBoundedCutoff([]byte("13.339999999999999999999"))
		if err != nil {
			t.Fatalf("ParseBoundedCutoff failed: %v", err)
		}
		res, err := c.Search(context.Background(), "medicina", SearchOptions{
			Nivel:        "ALL",
			MaxNota:      &v,
			MaxNotaExact: rat,
			Limit:        10,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.TotalMatching != 1 || res.Results[0].CodTit != "2509999" {
			t.Fatalf("expected 13.34 excluded by 13.339999999999999999999, got %+v", res.Results)
		}
	})

	t.Run("max-nota excludes N/A and grades above threshold", func(t *testing.T) {
		maxN := 12.0
		res, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "ALL", MaxNota: &maxN, Limit: 10})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.TotalMatching != 1 || res.Results[0].CodTit != "2509999" {
			t.Fatalf("expected only Vic (11.62), got %+v", res.Results)
		}
	})

	t.Run("tipo filter and offset/limit pagination", func(t *testing.T) {
		res, err := c.Search(context.Background(), "medicina", SearchOptions{
			Nivel:  "ALL",
			Tipo:   "publica",
			Sort:   "universidad",
			Offset: 1,
			Limit:  1,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.TotalMatching != 2 || res.Count != 1 || res.Results[0].CodTit != "2501362" {
			t.Fatalf("unexpected paginated result: total=%d count=%d results=%+v", res.TotalMatching, res.Count, res.Results)
		}
	})
}

func TestDetailInsertionCompareAndNotFound(t *testing.T) {
	var detalleInCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		switch vals.Get("action") {
		case "detalle":
			switch vals.Get("codTit") {
			case "missing":
				_, _ = w.Write([]byte(`""`))
				return
			case "badtuple":
				w.WriteHeader(http.StatusInternalServerError)
				return
			case "4316101":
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
			detalleInCalls.Add(1)
			if vals.Get("codTit") == "nodata" {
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
				"porcentajeIndefinidos":"NC",
				"porcentajeCotizacion":"100%",
				"baseMedia":"41 826,33 €"
			}`))
		case "detalleAmb":
			if vals.Get("ambito") == "999" {
				_, _ = w.Write([]byte(`""`))
				return
			}
			if vals.Get("ambito") == "emptyarr" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"tasaAfiliacion":"93,47","porcentajeAutonomos":"0,95","porcentajeCotizacion":"99,45","baseMedia":"44 526,31","sexo":"Hombre","ambito":"Medicina"},
				{"tasaAfiliacion":"94,03","porcentajeAutonomos":"0,81","porcentajeCotizacion":"99,79","baseMedia":"43 974,77","sexo":"Mujer","ambito":"Medicina"}
			]`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))

	t.Run("detail parses numbers and leaves N/D nil", func(t *testing.T) {
		d, err := c.Detail(context.Background(), "2501362", "41008362", "017")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if d.Places == nil || *d.Places != 352 {
			t.Fatalf("expected 352 places, got %v", d.Places)
		}
		if d.PricePerCreditEUR == nil || *d.PricePerCreditEUR != 12.62 {
			t.Fatalf("expected 12.62 EUR, got %v", d.PricePerCreditEUR)
		}
		if d.AdmissionGrade != nil || d.AdmissionGradeRaw != "N/D" {
			t.Fatalf("expected nil admission grade with raw N/D, got %v / %q", d.AdmissionGrade, d.AdmissionGradeRaw)
		}
		if d.ForeignLanguage == nil || *d.ForeignLanguage != false {
			t.Fatalf("expected foreign language false for 'No'")
		}
	})

	t.Run("detail empty string yields NotFoundError", func(t *testing.T) {
		_, err := c.Detail(context.Background(), "missing", "41008362", "017")
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("H01 insertion with omitted nivel resolves master level and field_code from detalle", func(t *testing.T) {
		ins, err := c.Insertion(context.Background(), "4316101", "28027035", "010", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ins.Level != "MASTER" || ins.FieldCode != "729" {
			t.Fatalf("expected authoritative level=MASTER field_code=729, got level=%q field_code=%q", ins.Level, ins.FieldCode)
		}
		if ins.ContributionBaseEUR == nil || *ins.ContributionBaseEUR != 29615.86 {
			t.Fatalf("expected 29615.86 EUR, got %v", ins.ContributionBaseEUR)
		}
		if ins.ScopeNote == "" || !strings.Contains(ins.TerminologyNote, "4 years after graduation") {
			t.Fatalf("expected scope note and 4-year horizon note, got scope=%q term=%q", ins.ScopeNote, ins.TerminologyNote)
		}
	})

	t.Run("H01 insertion rejects contradicting explicit nivel or ambito without calling detalleIn", func(t *testing.T) {
		before := detalleInCalls.Load()
		_, err := c.Insertion(context.Background(), "2501362", "41008362", "017", "MASTER", "")
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected ValidationError for level mismatch, got %T: %v", err, err)
		}
		_, err = c.Insertion(context.Background(), "2501362", "41008362", "017", "GRADO", "420")
		if !errors.As(err, &valErr) {
			t.Fatalf("expected ValidationError for ambito mismatch, got %T: %v", err, err)
		}
		if detalleInCalls.Load() != before {
			t.Fatalf("detalleIn must not be called on metadata mismatch (calls increased from %d to %d)", before, detalleInCalls.Load())
		}
	})

	t.Run("H01 insertion propagates detalle failure cleanly without calling detalleIn", func(t *testing.T) {
		before := detalleInCalls.Load()
		_, err := c.Insertion(context.Background(), "badtuple", "18009080", "017", "", "")
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || upErr.StatusCode != http.StatusInternalServerError {
			t.Fatalf("expected HTTP 500 UpstreamError from detalle, got %T: %v", err, err)
		}
		if detalleInCalls.Load() != before {
			t.Fatalf("detalleIn must not be called when detalle fails")
		}
	})

	t.Run("insertion distinguishes 0% from NC and labels contribution base honestly", func(t *testing.T) {
		ins, err := c.Insertion(context.Background(), "2501362", "41008362", "017", "GRADO", "721")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ins.SelfEmployedPct == nil || *ins.SelfEmployedPct != 0 {
			t.Fatalf("expected non-nil 0%% for porcentajeAutonomos, got %v", ins.SelfEmployedPct)
		}
		if ins.PermanentContractPct != nil || ins.PermanentContractRaw != "NC" {
			t.Fatalf("expected nil for NC permanent contract, got %v / %q", ins.PermanentContractPct, ins.PermanentContractRaw)
		}
		if ins.ContributionBaseEUR == nil || *ins.ContributionBaseEUR != 41826.33 {
			t.Fatalf("expected 41826.33 EUR contribution base, got %v", ins.ContributionBaseEUR)
		}
		if !strings.Contains(strings.ToLower(ins.TerminologyNote), "cotizaci") {
			t.Fatalf("expected terminology note clarifying base media de cotización, got %q", ins.TerminologyNote)
		}
	})

	t.Run("insertion empty string yields NotFoundError", func(t *testing.T) {
		_, err := c.Insertion(context.Background(), "nodata", "41008362", "017", "GRADO", "721")
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("compare parses rows and empty sentinels yield NotFoundError", func(t *testing.T) {
		cmp, err := c.CompareField(context.Background(), "721", "G")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cmp.FieldName != "Medicina" || len(cmp.Rows) != 2 {
			t.Fatalf("unexpected compare result: %+v", cmp)
		}
		if cmp.Rows[0].ContributionBaseEUR == nil || *cmp.Rows[0].ContributionBaseEUR != 44526.31 {
			t.Fatalf("expected 44526.31, got %v", cmp.Rows[0].ContributionBaseEUR)
		}

		for _, amb := range []string{"999", "emptyarr"} {
			_, err = c.CompareField(context.Background(), amb, "G")
			var nf *NotFoundError
			if !errors.As(err, &nf) {
				t.Fatalf("expected NotFoundError for ambito=%s, got %T: %v", amb, err, err)
			}
		}
	})
}

func TestUpstreamShapeDuplicateKeyRowCapAndMalformedNumbers(t *testing.T) {
	const validCard = `{"codTitula":"2501362","ccaa":"Andalucía","titulacion":"Grado en Medicina","tipoUniversidad":"Pública","nombreCentro":"Facultad","tipoCentro":"Propio","nombreUniversidad":"Universidad de Sevilla","notaCorte":"13.34","nivel":"GRADO","codCentro":"41008362","codUniv":"017","anio":"2025-2026","provincia":"Sevilla","modalidad":"1","idiomaextranjero":"0"}`

	t.Run("M02 wrong-shaped upstream responses return UpstreamError", func(t *testing.T) {
		searchPayloads := []string{
			`[null]`,
			`[{}]`,
			`[{"error":"maintenance"}]`,
			`[{"codTitula":"2501362","titulacion":"Grado","nombreUniversidad":"US","nivel":"MASTER","codCentro":"1","codUniv":"2"}]`,
		}
		for _, payload := range searchPayloads {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "GRADO"})
			srv.Close()
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("search payload %s: expected UpstreamError, got %T: %v", payload, err, err)
			}
		}

		// detail & insertion error objects must be UpstreamError (exit 1), NOT NotFoundError (exit 3)
		for _, payload := range []string{`{}`, `{"error":"maintenance"}`, `null`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.Detail(context.Background(), "2501362", "41008362", "017")
			srv.Close()
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("detail payload %s: expected UpstreamError, got %T: %v", payload, err, err)
			}
		}

		// compare wrong shapes return UpstreamError
		for _, payload := range []string{`[null]`, `[{}]`, `[{"error":"maintenance"}]`, `null`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.CompareField(context.Background(), "721", "G")
			srv.Close()
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("compare payload %s: expected UpstreamError, got %T: %v", payload, err, err)
			}
		}
	})

	t.Run("M04 duplicate and case-aliased keys rejected", func(t *testing.T) {
		dupPayloads := []string{
			`[` + strings.TrimSuffix(validCard, "}") + `,"notaCorte":"5"}]`,
			`[` + strings.TrimSuffix(validCard, "}") + `,"NOTACORTE":"5"}]`,
		}
		for _, payload := range dupPayloads {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "GRADO"})
			srv.Close()
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("duplicate/alias search payload: expected UpstreamError, got %T: %v", err, err)
			}
		}

		// Insertion duplicate / case-aliased baseMedia
		for _, badIns := range []string{
			`{"tasaAfiliacion":"94,92%","baseMedia":"41 826,33 €","baseMedia":"0"}`,
			`{"tasaAfiliacion":"94,92%","baseMedia":"41 826,33 €","BASEMEDIA":"1,00 €"}`,
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				vals, _ := url.ParseQuery(string(body))
				if vals.Get("action") == "detalle" {
					_, _ = w.Write([]byte(`{"titulacion":"Grado en Medicina","nivel":"GRADO","ambito":"721"}`))
					return
				}
				_, _ = w.Write([]byte(badIns))
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.Insertion(context.Background(), "2501362", "41008362", "017", "GRADO", "721")
			srv.Close()
			var upErr *UpstreamError
			if !errors.As(err, &upErr) {
				t.Fatalf("insertion payload %s: expected UpstreamError, got %T: %v", badIns, err, err)
			}
		}
	})

	t.Run("M03 compare streaming row cap rejects >100 rows", func(t *testing.T) {
		var b strings.Builder
		b.WriteByte('[')
		for i := 0; i < maxCompareRows+1; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"sexo":"Hombre","tasaAfiliacion":"90,00"}`)
		}
		b.WriteByte(']')
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(b.String()))
		}))
		defer srv.Close()
		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.CompareField(context.Background(), "721", "G")
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || !strings.Contains(upErr.Message, "safety limit") {
			t.Fatalf("expected row cap UpstreamError, got %T: %v", err, err)
		}
	})

	t.Run("M05 malformed numeric values remain nil with warning and are excluded by max-nota", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`[
				{"codTitula":"1","titulacion":"Grado A","nombreUniversidad":"US","nivel":"GRADO","codCentro":"1","codUniv":"1","notaCorte":"1,2.3","idiomaextranjero":"-1"},
				{"codTitula":"2","titulacion":"Grado B","nombreUniversidad":"US","nivel":"GRADO","codCentro":"2","codUniv":"1","notaCorte":"-1","idiomaextranjero":"-0"},
				{"codTitula":"3","titulacion":"Grado C","nombreUniversidad":"US","nivel":"GRADO","codCentro":"3","codUniv":"1","notaCorte":"13%€","idiomaextranjero":"0%"}
			]`))
		}))
		defer srv.Close()
		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.Search(context.Background(), "grado", SearchOptions{Nivel: "GRADO", Limit: 10})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, r := range res.Results {
			if r.CutoffGrade != nil {
				t.Fatalf("expected nil cutoff for malformed raw %q, got %v", r.CutoffGradeRaw, *r.CutoffGrade)
			}
			if len(r.Warnings) == 0 {
				t.Fatalf("expected warning for malformed raw %q", r.CutoffGradeRaw)
			}
			if r.ForeignLanguage != nil {
				t.Fatalf("expected nil foreign language for %q, got %v", r.ForeignLanguageRaw, *r.ForeignLanguage)
			}
		}

		// With --max-nota 5, NONE of these malformed cards should match!
		max5 := 5.0
		filtered, err := c.Search(context.Background(), "grado", SearchOptions{Nivel: "GRADO", MaxNota: &max5, MaxNotaExact: big.NewRat(5, 1)})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if filtered.TotalMatching != 0 {
			t.Fatalf("expected 0 matches for malformed cutoffs under max-nota=5, got %d", filtered.TotalMatching)
		}
	})

	t.Run("M07 upstream unpaired UTF-16 surrogate escape rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`[{"codTitula":"1","titulacion":"Bad \uD800 Title","nombreUniversidad":"US","nivel":"GRADO","codCentro":"1","codUniv":"1"}]`))
		}))
		defer srv.Close()
		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.Search(context.Background(), "bad", SearchOptions{Nivel: "GRADO"})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || !strings.Contains(upErr.Message, "surrogate") {
			t.Fatalf("expected surrogate UpstreamError, got %T: %v", err, err)
		}
	})
}

func TestHTTPGuards(t *testing.T) {
	t.Run("403 and 429 fail fast without retrying", func(t *testing.T) {
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(status)
			}))
			c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
			_, err := c.Search(context.Background(), "medicina", SearchOptions{})
			srv.Close()

			var upErr *UpstreamError
			if !errors.As(err, &upErr) || !upErr.Blocked || upErr.StatusCode != status || upErr.RetryAfter != "60" {
				t.Fatalf("status %d: expected blocked UpstreamError with Retry-After=60, got %v", status, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("status %d: expected 1 attempt (no retry), got %d", status, calls.Load())
			}
		}
	})

	t.Run("L04 oversized or invalid Retry-After is not echoed and multiple Retry-After fail closed", func(t *testing.T) {
		// 429 with 32 KiB garbage Retry-After must NOT echo it
		srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", strings.Repeat("x", 32768))
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		c429 := NewClient(WithBaseURL(srv429.URL), WithRetryDelay(0))
		_, err := c429.Search(context.Background(), "medicina", SearchOptions{})
		srv429.Close()
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || upErr.RetryAfter != "" {
			t.Fatalf("expected empty sanitized RetryAfter for garbage header, got %q (%v)", upErr.RetryAfter, err)
		}

		// 503 with two Retry-After headers ("0" then "45") must fail closed (1 attempt, no retry)
		var calls atomic.Int32
		srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Add("Retry-After", "0")
			w.Header().Add("Retry-After", "45")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		c503 := NewClient(WithBaseURL(srv503.URL), WithRetryDelay(0))
		_, err = c503.Search(context.Background(), "medicina", SearchOptions{})
		srv503.Close()
		if !errors.As(err, &upErr) || calls.Load() != 1 || upErr.RetryAfter != "" {
			t.Fatalf("expected fail-closed non-retryable 503 for multiple Retry-After, got calls=%d err=%v ra=%q", calls.Load(), err, upErr.RetryAfter)
		}
	})

	t.Run("503 with bounded Retry-After retries once and succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		res, err := c.Search(context.Background(), "medicina", SearchOptions{})
		if err != nil {
			t.Fatalf("expected retry success, got %v", err)
		}
		if calls.Load() != 2 || res.Count != 0 {
			t.Fatalf("expected 2 calls and 0 count, got calls=%d count=%d", calls.Load(), res.Count)
		}
	})

	t.Run("503 with large Retry-After does not retry", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.Search(context.Background(), "medicina", SearchOptions{})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || calls.Load() != 1 || upErr.RetryAfter != "120" {
			t.Fatalf("expected non-retryable 503 with calls=1 and hint 120, got err=%v calls=%d", err, calls.Load())
		}
	})

	t.Run("cross-origin redirect is blocked without leaking target URL", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Redirect(w, r, "https://evil.example.org/secret-token", http.StatusFound)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.Search(context.Background(), "medicina", SearchOptions{})
		if err == nil {
			t.Fatal("expected redirect error")
		}
		if strings.Contains(err.Error(), "evil.example.org") || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("error leaked redirect URL: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected non-retryable redirect block (1 call), got %d", calls.Load())
		}
	})

	t.Run("invalid UTF-8 and non-JSON rejected without retry", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte{0xff, 0xfe, '{', '}'})
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		_, err := c.Search(context.Background(), "medicina", SearchOptions{})
		var upErr *UpstreamError
		if !errors.As(err, &upErr) || calls.Load() != 1 {
			t.Fatalf("expected non-retryable UpstreamError for invalid UTF-8, got %v (calls=%d)", err, calls.Load())
		}
	})

	t.Run("pre-IO validation rejects invalid inputs without hitting network", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
		}))
		defer srv.Close()

		c := NewClient(WithBaseURL(srv.URL), WithRetryDelay(0))
		if _, err := c.Search(context.Background(), "   ", SearchOptions{}); err == nil {
			t.Fatal("expected blank query error")
		}
		if _, err := c.Search(context.Background(), "medicina", SearchOptions{Nivel: "DOCTORADO"}); err == nil {
			t.Fatal("expected invalid nivel error")
		}
		if _, err := c.Detail(context.Background(), "bad id", "41008362", "017"); err == nil {
			t.Fatal("expected invalid codTit error")
		}
		if _, err := c.CompareField(context.Background(), "721", "X"); err == nil {
			t.Fatal("expected invalid compare nivel error")
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 network calls on invalid params, got %d", calls.Load())
		}
	})
}

func TestClientLive(t *testing.T) {
	if os.Getenv("QEDU_LIVE") != "1" {
		t.Skip("set QEDU_LIVE=1 to run live QEDU API tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c := NewClient()

	res, err := c.Search(ctx, "medicina", SearchOptions{Nivel: "GRADO", Limit: 5})
	if err != nil {
		t.Fatalf("live Search GRADO medicina failed: %v", err)
	}
	if res.UpstreamTotal == 0 || res.Count == 0 {
		t.Fatalf("expected live medicina results, got %+v", res)
	}
	t.Logf("live Search GRADO medicina: upstream_total=%d returned=%d top=%s (%v)",
		res.UpstreamTotal, res.Count, res.Results[0].Title, res.Results[0].CutoffGradeRaw)

	detail, err := c.Detail(ctx, "2501362", "41008362", "017")
	if err != nil {
		t.Fatalf("live Detail failed: %v", err)
	}
	if detail.Title == "" || detail.FieldCode != "721" {
		t.Fatalf("unexpected live Detail: %+v", detail)
	}
	t.Logf("live Detail: %s | univ=%s | cutoff=%s | price=%s",
		detail.Title, detail.University, detail.CutoffGradeRaw, detail.PricePerCreditRaw)

	ins, err := c.Insertion(ctx, "2501362", "41008362", "017", "GRADO", "721")
	if err != nil {
		t.Fatalf("live Insertion failed: %v", err)
	}
	if ins.AffiliationRatePct == nil || ins.ContributionBaseEUR == nil {
		t.Fatalf("unexpected live Insertion: %+v", ins)
	}
	t.Logf("live Insertion GRADO: affiliation=%s baseMedia=%s", ins.AffiliationRateRaw, ins.ContributionBaseRaw)

	// H01 live verification: Master 4316101/28027035/010 with omitted nivel & ambito
	// MUST resolve authoritative level="MASTER" and field_code="729" (NOT GRADO!).
	masterIns, err := c.Insertion(ctx, "4316101", "28027035", "010", "", "")
	if err != nil {
		t.Fatalf("live Insertion MASTER with omitted nivel failed: %v", err)
	}
	if masterIns.Level != "MASTER" || masterIns.FieldCode != "729" {
		t.Fatalf("expected live MASTER insertion level=MASTER field_code=729, got level=%q field_code=%q",
			masterIns.Level, masterIns.FieldCode)
	}
	t.Logf("live Insertion MASTER (omitted nivel): level=%s field_code=%s affiliation=%s baseMedia=%s",
		masterIns.Level, masterIns.FieldCode, masterIns.AffiliationRateRaw, masterIns.ContributionBaseRaw)

	// H01 live verification: contradicting nivel MASTER on GRADO 2501362/41008362/017 MUST return ValidationError.
	_, err = c.Insertion(ctx, "2501362", "41008362", "017", "MASTER", "")
	var valErr *ValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError for live level mismatch, got %T: %v", err, err)
	}

	cmp, err := c.CompareField(ctx, "721", "G")
	if err != nil {
		t.Fatalf("live CompareField failed: %v", err)
	}
	if len(cmp.Rows) < 2 {
		t.Fatalf("expected >=2 sex comparison rows, got %+v", cmp)
	}
	t.Logf("live CompareField 721 (G): field=%s rows=%d", cmp.FieldName, len(cmp.Rows))
}
