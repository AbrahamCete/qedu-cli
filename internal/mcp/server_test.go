package mcp

import (
	"bytes"
	"context"
	"encoding/json"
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
	)
	if len(resps) != 4 {
		t.Fatalf("expected 4 responses, got %d: %v", len(resps), resps)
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
	}
	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("missing tool %q", name)
		}
	}
}

func TestMCPToolCallsAndValidation(t *testing.T) {
	srv := newMockQEDUServer(t, nil)
	defer srv.Close()
	client := qedu.NewClient(qedu.WithBaseURL(srv.URL), qedu.WithRetryDelay(0))

	resps := runSession(t, client,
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
	)
	if len(resps) != 11 {
		t.Fatalf("expected 11 responses, got %d", len(resps))
	}

	byID := map[float64]map[string]any{}
	for _, r := range resps {
		byID[r["id"].(float64)] = r
	}

	for _, id := range []float64{2, 3, 4, 5} {
		r := byID[id]
		if r["error"] != nil {
			t.Fatalf("id %.0f failed unexpectedly: %v", id, r)
		}
		res := r["result"].(map[string]any)
		if res["isError"] == true {
			t.Fatalf("id %.0f returned tool error: %v", id, res)
		}
	}

	// id 6: not_found returns tool result with isError=true
	r6 := byID[6]["result"].(map[string]any)
	if r6["isError"] != true {
		t.Fatalf("expected isError=true for missing detail, got %v", r6)
	}

	// id 7..11: JSON-RPC -32602 invalid params
	for _, id := range []float64{7, 8, 9, 10, 11} {
		r := byID[id]
		errObj, ok := r["error"].(map[string]any)
		if !ok || errObj["code"].(float64) != -32602 {
			t.Fatalf("id %.0f: expected -32602 error, got %v", id, r)
		}
	}
}

func TestMCPHardeningTimeoutCancelCollisionAndStalledStdout(t *testing.T) {
	t.Run("server timeout returns structured timeout tool error while client cancel suppresses reply", func(t *testing.T) {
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
		// id 200 will be canceled by client notification
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":200,"method":"tools/call","params":{"name":"qedu_search","arguments":{"query":"slow"}}}`+"\n")
		time.Sleep(25 * time.Millisecond)
		// Duplicate in-flight id collision on id 100
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":100,"method":"ping"}`+"\n")
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":200,"reason":"user canceled"}}`+"\n")
		time.Sleep(200 * time.Millisecond)
		_ = inW.Close()

		if err := <-done; err != nil {
			t.Fatalf("serveStdio error: %v", err)
		}

		sawTimeout100 := false
		sawDup100 := false
		sawReply200 := false
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("bad json %q: %v", line, err)
			}
			id, _ := m["id"].(float64)
			if id == 200 {
				sawReply200 = true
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
			t.Fatalf("expected duplicate in-flight error for id 100, got output:\n%s", out.String())
		}
		if !sawTimeout100 {
			t.Fatalf("expected structured timeout tool error for id 100, got output:\n%s", out.String())
		}
		if sawReply200 {
			t.Fatalf("expected client-canceled id 200 to suppress reply, got output:\n%s", out.String())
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
