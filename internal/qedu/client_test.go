package qedu

import (
	"context"
	"errors"
	"io"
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
		{name: "localhost uppercase ASCII", raw: "http://LOCALHOST:18080", want: "http://LOCALHOST:18080"},
		{name: "ipv4 loopback", raw: "http://127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{name: "ipv6 loopback bracketed", raw: "https://[::1]:8443/", want: "https://[::1]:8443"},
		{name: "empty", raw: "   ", wantErr: true},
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
		{name: "zero", raw: "0", wantOK: true, want: 0},
		{name: "missing N/D", raw: "N/D", wantOK: false},
		{name: "decimal rejected", raw: "12,5", wantOK: false},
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
			"idiomaextranjero": "0"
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
		res, err := c.Search(context.Background(), "medicina", SearchOptions{CCAA: "Andaluci\u0301a", Limit: 10})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.TotalMatching != 1 || res.Results[0].CodTit != "2501362" {
			t.Fatalf("expected Sevilla match, got %+v", res.Results)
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		switch vals.Get("action") {
		case "detalle":
			if vals.Get("codTit") == "missing" {
				_, _ = w.Write([]byte(`""`))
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
			if vals.Get("codTit") == "nodata" {
				_, _ = w.Write([]byte(`""`))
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

	t.Run("compare parses rows and empty string yields NotFoundError", func(t *testing.T) {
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

		_, err = c.CompareField(context.Background(), "999", "G")
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError for unknown ambito, got %T: %v", err, err)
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
		if err == nil || calls.Load() != 1 {
			t.Fatalf("expected non-retryable 503 with calls=1, got err=%v calls=%d", err, calls.Load())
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

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
	t.Logf("live Insertion: affiliation=%s baseMedia=%s", ins.AffiliationRateRaw, ins.ContributionBaseRaw)

	cmp, err := c.CompareField(ctx, "721", "G")
	if err != nil {
		t.Fatalf("live CompareField failed: %v", err)
	}
	if len(cmp.Rows) < 2 {
		t.Fatalf("expected >=2 sex comparison rows, got %+v", cmp)
	}
	t.Logf("live CompareField 721 (G): field=%s rows=%d", cmp.FieldName, len(cmp.Rows))
}
