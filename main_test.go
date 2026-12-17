package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const goodKey = "good-key-0123456789"

// fakeAeroAPI answers /flights/{ident} like AeroAPI: 401 without the right key.
func fakeAeroAPI(t *testing.T, gotQuery *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-apikey") != goodKey {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"title":"Invalid API key","status":401}`))
			return
		}
		if r.URL.Path != "/flights/UAL4" {
			t.Errorf("upstream path = %q", r.URL.Path)
		}
		*gotQuery = r.URL.RawQuery
		w.Write([]byte(`{"flights":[{"ident":"UAL4","terminal_origin":"C","gate_origin":"C71"}],"links":null,"num_pages":1}`))
	}))
}

func connect(t *testing.T, endpoint string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: endpoint}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func newTestServer(t *testing.T, baseURL string) *httptest.Server {
	ts := httptest.NewServer(handler(&upstream{baseURL: baseURL, client: http.DefaultClient}))
	t.Cleanup(ts.Close)
	return ts
}

func callText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("content = %d items", len(res.Content))
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func TestGetFlight(t *testing.T) {
	var q string
	up := fakeAeroAPI(t, &q)
	defer up.Close()
	ts := newTestServer(t, up.URL)

	session := connect(t, ts.URL+"/mcp/"+goodKey)
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "get_flight" {
		t.Fatalf("tools = %+v, err = %v", tools, err)
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_flight",
		Arguments: map[string]any{"ident": "UAL4", "start": "2026-12-18", "max_pages": 9},
	})
	if err != nil || res.IsError {
		t.Fatalf("call: res=%+v err=%v", res, err)
	}
	if text := callText(t, res); !strings.Contains(text, `"terminal_origin":"C"`) {
		t.Errorf("text = %s", text)
	}
	if q != "max_pages=5&start=2026-12-18" {
		t.Errorf("upstream query = %q", q)
	}
}

func TestUpstreamErrorIsToolError(t *testing.T) {
	var q string
	up := fakeAeroAPI(t, &q)
	defer up.Close()
	ts := newTestServer(t, up.URL)

	res, err := connect(t, ts.URL+"/mcp/bad-key-0123456789").CallTool(context.Background(),
		&mcp.CallToolParams{Name: "get_flight", Arguments: map[string]any{"ident": "UAL4"}})
	if err != nil {
		t.Fatal(err)
	}
	if text := callText(t, res); !res.IsError || !strings.Contains(text, "HTTP 401") || !strings.Contains(text, "Invalid API key") {
		t.Errorf("res = %+v, text = %s", res, text)
	}
}

func TestAuth(t *testing.T) {
	ts := newTestServer(t, "http://unused.invalid")
	for path, want := range map[string]int{
		"/healthz":                              200,
		"/mcp":                                  401,
		"/mcp/wrong":                            404,
		"/":                                     404,
		"/.well-known/oauth-protected-resource": 404,
	} {
		resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if path == "/healthz" {
			resp, _ = http.Get(ts.URL + path)
			resp.Body.Close()
		}
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, resp.StatusCode, want)
		}
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+goodKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("bearer /mcp: status %d", resp.StatusCode)
	}
}

func TestBearerKeyIsForwarded(t *testing.T) {
	var q string
	up := fakeAeroAPI(t, &q)
	defer up.Close()
	ts := newTestServer(t, up.URL)

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_flight","arguments":{"ident":"UAL4"}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+goodKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "terminal_origin") || strings.Contains(string(b), `"isError":true`) {
		t.Errorf("status %d, body %s", resp.StatusCode, b)
	}
}
