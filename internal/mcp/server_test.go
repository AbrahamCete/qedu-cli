package mcp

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
	"time"

	"github.com/AbrahamCete/qedu-cli/internal/qedu"
)

func newMockQEDUServer(t *testing.T, slowCh <-chan struct{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		if vals.Get("consulta") == "slow" && slowCh != nil {
			select {
			case <-slowCh:
			case <-r.Context().Done():
				return
			}
		}
		if vals.Get("consulta") == "redirect_evil" {
			http.Redirect(w, r, "https://evil.example.org/leak", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json;charset=UTF-8")
		switch vals.Get("action") {
		case "tarjeta":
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

const initReq = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`

func runSession(t *testing.T, client *qedu.Client, lines ...string) []map[string]any {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	if err := ServeStdio(context.Background(), client, "0.1.0", strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON response line %q: %v", line, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func TestMCPHandshakeAndToolsList(t *testing.T) {
	srv := newMockQEDUServer(t, nil)
	defer srv.Close()
	client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

	resps := runSession(t, client,
		`{"jsonrpc":"2.0","id":0,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":"p1","method":"ping"}`,
		initReq,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"cursor":"never-issued"}}`,
	)
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d: %v", len(resps), resps)
	}
	if resps[0]["error"] == nil {
		t.Fatalf("expected pre-init tools/list error, got %v", resps[0])
	}
	if resps[1]["error"] != nil {
		t.Fatalf("expected pre-init ping success, got %v", resps[1])
	}
	initRes := resps[2]["result"].(map[string]any)
	serverInfo := initRes["serverInfo"].(map[string]any)
	if serverInfo["name"] != "qedu-cli" {
		t.Fatalf("unexpected serverInfo: %v", serverInfo)
	}
	tools := resps[3]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(tools))
	}
	wantNames := map[string]bool{
		"qedu_search":        false,
		"qedu_detail":        false,
		"qedu_insertion":     false,
		"qedu_compare_field": false,
	}
	for _, rawTool := range tools {
		tool := rawTool.(map[string]any)
		name := tool["name"].(string)
		if _, ok := wantNames[name]; !ok {
			t.Fatalf("unexpected tool %q", name)
		}
		wantNames[name] = true
		ann := tool["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != true {
			t.Fatalf("tool %s has wrong annotations: %v", name, ann)
		}
		// M08: verify aligned inputSchema constraints
		if name == "qedu_search" {
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			for _, f := range []string{"query", "ccaa", "provincia", "universidad"} {
				p := props[f].(map[string]any)
				if p["minLength"].(float64) != 1 || p["maxLength"].(float64) != 200 || p["pattern"].(string) != `\S` {
					t.Fatalf("qedu_search.%s schema misaligned: %v", f, p)
				}
			}
		}
	}
	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("missing tool %q", name)
		}
	}
	// L06: non-empty cursor rejected with -32602
	errObj, ok := resps[4]["error"].(map[string]any)
	if !ok || errObj["code"].(float64) != -32602 {
		t.Fatalf("expected -32602 for non-empty cursor, got %v", resps[4])
	}
}

func TestMCPToolCallsAndValidation(t *testing.T) {
	srv := newMockQEDUServer(t, nil)
	defer srv.Close()
	client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

	q110 := strings.Repeat("é", 110)
	q201 := strings.Repeat("é", 201)

	// Split into two sessions so each stays well below maxInflightToolCalls (16)
	// even when stdin is buffered all at once under -race scheduling jitter.
	resps1 := runSession(t, client,
		initReq,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","nivel":"GRADO","max_nota":13.5,"limit":5,"offset":0}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"qedu_detail","arguments":{"cod_tit":"2501362","cod_centro":"41008362","cod_univ":"017"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"qedu_insertion","arguments":{"cod_tit":"2501362","cod_centro":"41008362","cod_univ":"017","nivel":"GRADO","ambito":"721"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"qedu_compare_field","arguments":{"ambito":"721","nivel":"G"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"qedu_detail","arguments":{"cod_tit":"missing","cod_centro":"41008362","cod_univ":"017"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","limit":1.5}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"qedu_compare_field","arguments":{"ambito":"721","nivel":"GRADO"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","unknown":true}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"_meta":{"progressToken":true},"name":"qedu_search","arguments":{"query":"medicina"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"a","query":"b"}}}`,
		// H01: master insertion with omitted nivel resolves MASTER + 729
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"qedu_insertion","arguments":{"cod_tit":"4316101","cod_centro":"28027035","cod_univ":"010"}}}`,
		// H01: contradicting nivel rejected with -32602
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"qedu_insertion","arguments":{"cod_tit":"2501362","cod_centro":"41008362","cod_univ":"017","nivel":"MASTER"}}}`,
	)
	resps2 := runSession(t, client,
		initReq,
		// M06: max_nota float64 rounding bypasses rejected with -32602
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","max_nota":14.0000000000000001}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","max_nota":-1e-9999}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina","max_nota":1e-9999}}}`,
		// M07: unpaired surrogate escape & C1 CSI rejected with -32602
		`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"a\uD800b"}}}`,
		`{"jsonrpc":"2.0","id":18,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"a\u009bb"}}}`,
		// M08: whitespace-padded codes rejected before trimming; 110 accented runes pass; 201 rejected
		`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"qedu_detail","arguments":{"cod_tit":"2501362","cod_centro":"41008362","cod_univ":" 017 "}}}`,
		`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"qedu_compare_field","arguments":{"ambito":" 721 "}}}`,
		`{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"`+q110+`"}}}`,
		`{"jsonrpc":"2.0","id":22,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"`+q201+`"}}}`,
		// L13: blocked redirect omits status_code and retry_after
		`{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"redirect_evil"}}}`,
	)
	resps := append(resps1, resps2...)

	byID := map[float64]map[string]any{}
	for _, r := range resps {
		byID[r["id"].(float64)] = r
	}

	for _, id := range []float64{2, 3, 4, 5, 12, 21} {
		r := byID[id]
		if r == nil || r["error"] != nil {
			t.Fatalf("id %.0f failed unexpectedly: %v", id, r)
		}
		res := r["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("id %.0f returned tool error: %v", id, res)
		}
	}

	// Verify H01 master resolution on id 12
	text12 := byID[12]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text12, `"level": "MASTER"`) || !strings.Contains(text12, `"field_code": "729"`) {
		t.Fatalf("expected MASTER + 729 on id 12, got:\n%s", text12)
	}

	// id 6: not_found returns tool result with isError=true
	r6 := byID[6]["result"].(map[string]any)
	if r6["isError"] != true {
		t.Fatalf("expected isError=true for missing detail, got %v", r6)
	}

	// L13: id 23 upstream_error omits status_code=0 and retry_after=""
	r23 := byID[23]["result"].(map[string]any)
	if r23["isError"] != true {
		t.Fatalf("expected isError=true for blocked redirect, got %v", r23)
	}
	text23 := r23["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(text23, `"status_code"`) || strings.Contains(text23, `"retry_after"`) {
		t.Fatalf("L13: expected status_code/retry_after omitted when zero/empty, got:\n%s", text23)
	}

	// JSON-RPC -32602 invalid params
	for _, id := range []float64{7, 8, 9, 10, 11, 13, 14, 15, 16, 17, 18, 19, 20, 22} {
		r := byID[id]
		if r == nil {
			t.Fatalf("missing response for id %.0f", id)
		}
		errObj, ok := r["error"].(map[string]any)
		if !ok || errObj["code"].(float64) != -32602 {
			t.Fatalf("id %.0f: expected -32602 error, got %v", id, r)
		}
	}
}

func TestMCPCapabilitiesProgressTokenIDsDepthAndFrameBoundary(t *testing.T) {
	t.Run("L05 invalid client capabilities and fractional progressToken rejected", func(t *testing.T) {
		badInits := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{"listChanged":"no"}},"clientInfo":{"name":"c","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":null},"clientInfo":{"name":"c","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"sampling":17},"clientInfo":{"name":"c","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"ping","params":{"_meta":{"progressToken":1.5}}}`,
		}
		resps := runSession(t, nil, badInits...)
		if len(resps) != len(badInits) {
			t.Fatalf("expected %d responses, got %d", len(badInits), len(resps))
		}
		for i, r := range resps {
			errObj, ok := r["error"].(map[string]any)
			if !ok || errObj["code"].(float64) != -32602 {
				t.Fatalf("case %d: expected -32602, got %v", i, r)
			}
		}

		// Valid capabilities with extension namespace and integral progressToken succeed
		okResps := runSession(t, nil,
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{"listChanged":true},"sampling":{},"customExt":{"enabled":true}},"clientInfo":{"name":"c","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":{"progressToken":1.0}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"ping","params":{"_meta":{"progressToken":"tok-1"}}}`,
		)
		for i, r := range okResps {
			if r["error"] != nil {
				t.Fatalf("valid case %d failed: %v", i, r)
			}
		}
	})

	t.Run("M11 integral numeric IDs 1.0 and 1e0 accepted, unpaired surrogate string ID rejected", func(t *testing.T) {
		var out bytes.Buffer
		input := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1.0,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":2e0,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":"\uD800","method":"ping"}`,
		}, "\n") + "\n"
		if err := ServeStdio(context.Background(), nil, "0.1.0", strings.NewReader(input), &out); err != nil {
			t.Fatalf("ServeStdio error: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 lines, got %d: %s", len(lines), out.String())
		}
		if !strings.Contains(lines[0], `"id":1.0`) || strings.Contains(lines[0], `"error"`) {
			t.Fatalf("expected id 1.0 preserved and succeeded, got %s", lines[0])
		}
		if !strings.Contains(lines[1], `"id":2e0`) || strings.Contains(lines[1], `"error"`) {
			t.Fatalf("expected id 2e0 preserved and succeeded, got %s", lines[1])
		}
		if !strings.Contains(lines[2], `"code":-32600`) {
			t.Fatalf("expected -32600 for unpaired surrogate string ID, got %s", lines[2])
		}
	})

	t.Run("M13 streaming depth validation accepts 64 and rejects 65", func(t *testing.T) {
		buildNested := func(depth int) string {
			return strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth)
		}
		// Depth 64 inside extension field passes
		okFrame := `{"jsonrpc":"2.0","id":1,"method":"ping","ext":` + buildNested(64) + `}`
		// Depth 65 inside extension field rejected
		badFrame := `{"jsonrpc":"2.0","id":2,"method":"ping","ext":` + buildNested(66) + `}`
		resps := runSession(t, nil, okFrame, badFrame)
		if len(resps) != 2 {
			t.Fatalf("expected 2 responses, got %d", len(resps))
		}
		if resps[0]["error"] != nil {
			t.Fatalf("depth 64 should succeed, got %v", resps[0])
		}
		if resps[1]["error"] == nil {
			t.Fatalf("depth 66 should fail, got %v", resps[1])
		}
	})

	t.Run("L07 exact 10 MiB payload passes with EOF, LF, and CRLF; 10 MiB+1 fails and recovers", func(t *testing.T) {
		base := `{"jsonrpc":"2.0","id":90,"method":"ping"}`
		padExact := maxFrameBytes - len(base)
		exactPayload := base + strings.Repeat(" ", padExact)
		if len(exactPayload) != maxFrameBytes {
			t.Fatalf("bad exact length %d", len(exactPayload))
		}

		for _, tc := range []struct {
			name   string
			suffix string
		}{
			{name: "EOF", suffix: ""},
			{name: "LF", suffix: "\n"},
			{name: "CRLF", suffix: "\r\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				if err := ServeStdio(context.Background(), nil, "0.1.0", strings.NewReader(exactPayload+tc.suffix), &out); err != nil {
					t.Fatalf("ServeStdio failed: %v", err)
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &m); err != nil {
					t.Fatalf("invalid json response: %v", err)
				}
				if m["error"] != nil || m["id"].(float64) != 90 {
					t.Fatalf("expected 10 MiB payload with %s to succeed, got %v", tc.name, m)
				}
			})
		}

		// Oversized (10 MiB + 1 byte) + LF fails with -32600, followed by valid line id 92 which succeeds
		over := exactPayload + " \n" + `{"jsonrpc":"2.0","id":92,"method":"ping"}` + "\n"
		var out bytes.Buffer
		if err := ServeStdio(context.Background(), nil, "0.1.0", strings.NewReader(over), &out); err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 responses (oversized + recovered), got %d: %s", len(lines), out.String())
		}
		if !strings.Contains(lines[0], `-32600`) {
			t.Fatalf("expected -32600 for 10 MiB+1 frame, got %s", lines[0])
		}
		if !strings.Contains(lines[1], `"id":92`) || strings.Contains(lines[1], `"error"`) {
			t.Fatalf("expected recovery on id 92, got %s", lines[1])
		}
	})
}

type timeoutRoundTripper struct{}

func (timeoutRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestMCPHardeningTimeoutCancelCollisionAndStalledStdout(t *testing.T) {
	t.Run("M10 transport timeout shorter than tool deadline maps to structured timeout error", func(t *testing.T) {
		client := qedu.NewClient(
			qedu.WithBaseURL("http://127.0.0.1:1"),
			qedu.WithHTTPClient(&http.Client{Transport: timeoutRoundTripper{}}),
			qedu.WithRetryDelay(0),
		)
		resps := runSession(t, client,
			initReq,
			`{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"medicina"}}}`,
		)
		if len(resps) != 2 {
			t.Fatalf("expected 2 responses, got %d", len(resps))
		}
		res := resps[1]["result"].(map[string]any)
		if res["isError"] != true {
			t.Fatalf("expected isError=true, got %v", res)
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if !strings.Contains(txt, `"code": "timeout"`) {
			t.Fatalf("M10: expected structured timeout error, got:\n%s", txt)
		}
	})

	t.Run("server timeout returns structured timeout while M11 7.0 cancel suppresses reply", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		srv := newMockQEDUServer(t, release)
		defer srv.Close()
		client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

		inR, inW := io.Pipe()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- serveStdio(context.Background(), client, "0.1.0", inR, &out, serveOptions{
				toolTimeout:          120 * time.Millisecond,
				eofDrainTimeout:      500 * time.Millisecond,
				writeShutdownTimeout: 100 * time.Millisecond,
			})
		}()

		_, _ = io.WriteString(inW, initReq+"\n")
		// id 100 will hit server timeout
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":100,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"slow"}}}`+"\n")
		// id 7 will be canceled via equivalent numeric spelling 7.0 (M11)
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"slow"}}}`+"\n")
		time.Sleep(25 * time.Millisecond)
		// Duplicate in-flight id collision on id 100 via equivalent 1e2
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1e2,"method":"ping"}`+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7.0,"reason":"user canceled"}}`+"\n")
		time.Sleep(200 * time.Millisecond)
		_ = inW.Close()

		if err := <-done; err != nil {
			t.Fatalf("serveStdio error: %v", err)
		}

		sawTimeout100 := false
		sawDup100 := false
		sawReply7 := false
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("bad json %q: %v", line, err)
			}
			id, _ := m["id"].(float64)
			if id == 7 {
				sawReply7 = true
			}
			if id == 100 {
				if errObj, ok := m["error"].(map[string]any); ok && strings.Contains(errObj["message"].(string), "duplicate in-flight") {
					sawDup100 = true
				}
				if resObj, ok := m["result"].(map[string]any); ok && resObj["isError"] == true {
					content := resObj["content"].([]any)[0].(map[string]any)["text"].(string)
					if strings.Contains(content, `"code": "timeout"`) {
						sawTimeout100 = true
					}
				}
			}
		}
		if !sawDup100 {
			t.Fatalf("expected duplicate in-flight error for id 100/1e2, got output:\n%s", out.String())
		}
		if !sawTimeout100 {
			t.Fatalf("expected structured timeout tool error for id 100, got output:\n%s", out.String())
		}
		if sawReply7 {
			t.Fatalf("expected client-canceled id 7 (via requestId 7.0) to suppress reply, got output:\n%s", out.String())
		}
	})

	t.Run("M12 EOF with stalled stdout exits within bounded drain deadline and surfaces flush error", func(t *testing.T) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		defer outR.Close()

		done := make(chan error, 1)
		go func() {
			done <- serveStdio(context.Background(), nil, "0.1.0", inR, outW, serveOptions{
				toolTimeout:          time.Second,
				eofDrainTimeout:      120 * time.Millisecond,
				writeShutdownTimeout: 80 * time.Millisecond,
			})
		}()

		_, _ = io.WriteString(inW, initReq+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`+"\n")
		_ = inW.Close()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected non-nil flush timeout error on stalled stdout EOF")
			}
		case <-time.After(600 * time.Millisecond):
			t.Fatal("M12: serveStdio hung on stalled stdout after stdin EOF")
		}
	})

	t.Run("SIGTERM shuts down promptly even when stdout is stalled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		inR, inW := io.Pipe()
		defer inW.Close()
		outR, outW := io.Pipe()
		defer outR.Close()

		var started atomic.Bool
		done := make(chan error, 1)
		go func() {
			started.Store(true)
			done <- serveStdio(ctx, nil, "0.1.0", inR, outW, serveOptions{
				toolTimeout:          time.Second,
				eofDrainTimeout:      time.Second,
				writeShutdownTimeout: 80 * time.Millisecond,
			})
		}()

		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
		time.Sleep(30 * time.Millisecond)
		cancel()

		select {
		case <-done:
			if !started.Load() {
				t.Fatal("server never started")
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("serveStdio did not exit promptly on context cancel with stalled stdout")
		}
	})
}

func TestMapDomainErrorTimeoutHelper(t *testing.T) {
	resp := mapDomainError(json.RawMessage("1"), errors.Join(errors.New("wrapped"), context.DeadlineExceeded))
	res, ok := resp.Result.(toolCallResult)
	if !ok || !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, `"code": "timeout"`) {
		t.Fatalf("expected timeout toolCallResult, got %+v", resp)
	}
}
